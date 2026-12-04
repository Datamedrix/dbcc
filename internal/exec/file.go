package exec

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"dbcc/internal/sqltext"
)

// FileProgress describes a running file script (Runner.RunFile).
type FileProgress struct {
	Read, Size int64 // bytes read so far; file size (0 = unknown)
	Statements int   // statements started so far (repeats of "GO n" count once)
	Line       int   // line of the statement about to run
}

// FileRun configures Runner.RunFile.
type FileRun struct {
	// Name is the file as shown in messages and in the confirmation.
	Name string
	// Size is the file size in bytes for the progress (0 = unknown).
	Size int64
	// Quiet is the mode of the source command (A30): successful
	// statements without result, warning or error are counted instead of
	// logged, none of them is written to the history (Message.Source is
	// set), confirm_writes asks once for the whole file, and a summary
	// closes the run. Without Quiet the file runs exactly like RunScript
	// on its whole text (dbcc -f), only streamed.
	Quiet bool
	// Stop is asked before every statement; true ends the run with
	// ErrStopped (F8: the running statement itself is cancelled through
	// the session, not through ctx, which would close a MySQL connection).
	Stop func() bool
	// Progress is called before every statement (on the runner's
	// goroutine; throttle in the callback).
	Progress func(FileProgress)
}

// ErrStopped ends a file script that was stopped between statements.
var ErrStopped = fmt.Errorf("stopped")

// FileSummary is the outcome of Runner.RunFile.
type FileSummary struct {
	Statements int   // statements run successfully
	Affected   int64 // sum of the affected rows reported
	Duration   time.Duration
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// quietSink forwards results and the messages worth reading (errors,
// warnings, statements that returned rows, notes) and counts the rest.
type quietSink struct {
	next     Sink
	affected int64
}

func (q *quietSink) Result(r *Result) {
	if q.next != nil {
		q.next.Result(r)
	}
}

func (q *quietSink) Message(m Message) {
	if m.Affected > 0 {
		q.affected += m.Affected
	}
	if m.Err == nil && len(m.Warnings) == 0 && m.Returned < 0 && m.Info == "" {
		return
	}
	if q.next != nil {
		q.next.Message(m)
	}
}

// utf8BOM is skipped at the start of a file script.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// RunFile reads a script from rd and runs it statement by statement with
// the dialect splitter, streamed: memory is bounded by the largest
// statement, so multi-gigabyte dumps run without being loaded (A30). It
// stops at the first error like RunScript; statement lines are lines of
// the file. A UTF-8 byte order mark at the start is skipped.
func (r *Runner) RunFile(ctx context.Context, rd io.Reader, fr FileRun) (FileSummary, error) {
	start := time.Now()
	var sum FileSummary
	cr := &countingReader{r: rd}
	br := bufio.NewReaderSize(cr, 64<<10)
	if b, err := br.Peek(len(utf8BOM)); err == nil && bytes.Equal(b, utf8BOM) {
		_, _ = br.Discard(len(utf8BOM))
	}

	var qs *quietSink
	if fr.Quiet {
		if err := r.confirmFile(fr); err != nil {
			return sum, err
		}
		oldSink, oldConfirm, oldSource := r.Sink, r.Confirm, r.source
		qs = &quietSink{next: oldSink}
		r.Sink = qs
		// Confirmed once for the whole file (or not needed): confirm_writes
		// must not ask for every statement.
		r.Confirm = func(string) bool { return true }
		r.source = fr.Name
		defer func() { r.Sink, r.Confirm, r.source = oldSink, oldConfirm, oldSource }()
	}

	started := 0
	err := sqltext.Stream(r.Sess.Dialect.Splitter(), br, func(st sqltext.Statement, last bool) error {
		if fr.Stop != nil && fr.Stop() {
			return ErrStopped
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		started++
		if fr.Progress != nil {
			fr.Progress(FileProgress{Read: cr.n - int64(br.Buffered()), Size: fr.Size, Statements: started, Line: st.Line})
		}
		count := st.Count
		if count < 1 {
			count = 1
		}
		for k := 0; k < count; k++ {
			if err := r.RunStatement(ctx, st, last && k == count-1); err != nil {
				return err
			}
		}
		sum.Statements++
		return nil
	})
	sum.Duration = time.Since(start)
	if qs != nil {
		sum.Affected = qs.affected
		r.summary(fr.Name, sum, err)
	}
	return sum, err
}

// confirmFile asks once before a file runs on a confirm_writes profile.
// A read-only profile is not asked: its guard rejects every write.
func (r *Runner) confirmFile(fr FileRun) error {
	p := r.Sess.Profile
	if !p.ConfirmWrites || p.ReadOnly {
		return nil
	}
	if r.Confirm == nil || !r.Confirm(fmt.Sprintf("-- all statements of %s%s", fr.Name, sizeNote(fr.Size))) {
		return ErrDeclined
	}
	return nil
}

func sizeNote(n int64) string {
	if n <= 0 {
		return ""
	}
	return " (" + FormatBytes(n) + ")"
}

// summary writes the closing note of a quiet file run to the message log.
func (r *Runner) summary(name string, sum FileSummary, err error) {
	var b strings.Builder
	fmt.Fprintf(&b, "source %s: ", name)
	switch {
	case err == nil:
		fmt.Fprintf(&b, "%s ok", plural(sum.Statements, "statement"))
	case err == ErrStopped:
		fmt.Fprintf(&b, "stopped (F8) after %s", plural(sum.Statements, "statement"))
	default:
		fmt.Fprintf(&b, "failed after %s", plural(sum.Statements, "successful statement"))
	}
	if sum.Affected > 0 {
		fmt.Fprintf(&b, ", %s affected", plural64(sum.Affected, "row"))
	}
	fmt.Fprintf(&b, ", %s", sum.Duration.Round(time.Millisecond))
	if r.Sink != nil {
		r.Sink.Message(Message{Time: time.Now(), Info: b.String(), Affected: -1, Returned: -1})
	}
}

func plural(n int, word string) string { return plural64(int64(n), word) }

func plural64(n int64, word string) string {
	s := groupThousands(n) + " " + word
	if n != 1 {
		s += "s"
	}
	return s
}

// groupThousands writes n with "," every three digits (12,345).
func groupThousands(n int64) string {
	s := fmt.Sprint(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// FormatBytes renders a size for people: 512 B, 3.4 KB, 1.2 GB (powers of
// 1024).
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
