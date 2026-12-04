package exec_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"dbcc/internal/config"
	"dbcc/internal/dialect"
	"dbcc/internal/dialect/postgres"
	"dbcc/internal/exec"
	"dbcc/internal/session"
	"dbcc/internal/sqltext"
)

// A database/sql driver that records every statement it gets. SELECT
// returns one row; a statement containing FAIL fails.
type recDriver struct {
	mu    sync.Mutex
	stmts []string
}

var rec = &recDriver{}

func init() {
	sql.Register("dbcc-filerun", rec)
	dialect.Register("filerun-pg", &fileDialect{Postgres: &postgres.Postgres{}})
	dialect.Register("filerun-my", &fileDialect{Postgres: &postgres.Postgres{}, split: sqltext.NewMySQL()})
}

func (d *recDriver) reset() { d.mu.Lock(); d.stmts = nil; d.mu.Unlock() }

func (d *recDriver) got() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.stmts...)
}

func (d *recDriver) record(q string) error {
	d.mu.Lock()
	d.stmts = append(d.stmts, q)
	d.mu.Unlock()
	if strings.Contains(q, "FAIL") {
		return errors.New("boom")
	}
	return nil
}

func (d *recDriver) Open(string) (driver.Conn, error) { return recConn{d}, nil }

type recConn struct{ d *recDriver }

func (recConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("no prepare") }
func (recConn) Close() error                        { return nil }
func (recConn) Begin() (driver.Tx, error)           { return nil, errors.New("no transactions") }
func (c recConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if err := c.d.record(q); err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}
func (c recConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if err := c.d.record(q); err != nil {
		return nil, err
	}
	return &oneRow{}, nil
}

type oneRow struct{ done bool }

func (*oneRow) Columns() []string { return []string{"x"} }
func (*oneRow) Close() error      { return nil }
func (r *oneRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = "1"
	return nil
}

// fileDialect is PostgreSQL's statement handling on the recording driver.
type fileDialect struct {
	*postgres.Postgres
	split sqltext.Splitter
}

func (f *fileDialect) Open(context.Context, *config.Profile, config.Credentials, string) (*sql.DB, error) {
	return sql.Open("dbcc-filerun", "")
}
func (f *fileDialect) Detect(context.Context, dialect.Conn) (dialect.Dialect, error) { return nil, nil }
func (f *fileDialect) SessionID(context.Context, dialect.Conn) (string, error)       { return "", nil }
func (f *fileDialect) CurrentDatabase(context.Context, dialect.Conn) (string, error) { return "", nil }
func (f *fileDialect) CurrentSchema(context.Context, dialect.Conn) (string, error)   { return "", nil }
func (f *fileDialect) SetReadOnly(context.Context, dialect.Conn) error               { return nil }
func (f *fileDialect) SetAutocommit(context.Context, dialect.Conn, bool) error       { return nil }
func (f *fileDialect) Splitter() sqltext.Splitter {
	if f.split != nil {
		return f.split
	}
	return f.Postgres.Splitter()
}

type logSink struct {
	msgs    []exec.Message
	results int
}

func (s *logSink) Result(*exec.Result)    { s.results++ }
func (s *logSink) Message(m exec.Message) { s.msgs = append(s.msgs, m) }

func newFileRunner(t *testing.T, p *config.Profile) (*exec.Runner, *logSink) {
	t.Helper()
	if p.Driver == "" {
		p.Driver = "filerun-pg"
	}
	p.Name = "t"
	s, err := session.Open(context.Background(), p, config.Credentials{}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	sink := &logSink{}
	rec.reset()
	return exec.NewRunner(s, sink), sink
}

func script(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "INSERT INTO t VALUES (%d, 'a;b');\n", i)
		if i%7 == 0 {
			b.WriteString("-- note; not a statement\n/* block ; */\n")
		}
	}
	return b.String()
}

// RunFile without Quiet runs exactly what RunScript runs on the whole text.
func TestRunFileMatchesRunScript(t *testing.T) {
	src := script(500) + "SELECT 1"
	r, sink := newFileRunner(t, &config.Profile{})
	if err := r.RunScript(context.Background(), src, 0); err != nil {
		t.Fatal(err)
	}
	want, wantMsgs := rec.got(), len(sink.msgs)
	r, sink = newFileRunner(t, &config.Profile{})
	sum, err := r.RunFile(context.Background(), strings.NewReader(src), exec.FileRun{Name: "x.sql"})
	if err != nil {
		t.Fatal(err)
	}
	got := rec.got()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("statements differ: %d vs %d", len(got), len(want))
	}
	if len(sink.msgs) != wantMsgs || sum.Statements != 501 {
		t.Fatalf("messages %d (want %d), statements %d", len(sink.msgs), wantMsgs, sum.Statements)
	}
}

func TestRunFileQuiet(t *testing.T) {
	src := "\xEF\xBB\xBF" + script(20) + "SELECT 1;\nINSERT INTO t VALUES (99);\n"
	r, sink := newFileRunner(t, &config.Profile{})
	var sources []string
	r.AfterStatement = func(m exec.Message) { sources = append(sources, m.Source) }
	sum, err := r.RunFile(context.Background(), strings.NewReader(src), exec.FileRun{Name: "dump.sql", Quiet: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.got(); !strings.HasPrefix(got[0], "INSERT INTO t VALUES (1,") {
		t.Fatalf("BOM not skipped: %q", got[0])
	}
	if sum.Statements != 22 || sum.Affected != 21 {
		t.Fatalf("summary %+v", sum)
	}
	// The SELECT's message and the summary; the inserts are only counted.
	if len(sink.msgs) != 2 || sink.msgs[0].Returned != 1 {
		t.Fatalf("messages: %+v", sink.msgs)
	}
	if s := sink.msgs[1].Info; !strings.HasPrefix(s, "source dump.sql: 22 statements ok, 21 rows affected, ") {
		t.Fatalf("summary %q", s)
	}
	if len(sources) != 22 || sources[0] != "dump.sql" {
		t.Fatalf("sources %v", sources)
	}
	if r.AfterStatement == nil || sink.results != 1 {
		t.Fatal("results not forwarded")
	}
}

func TestRunFileStopsAtFirstError(t *testing.T) {
	src := "INSERT INTO t VALUES (1);\n\nINSERT INTO t VALUES (FAIL);\nINSERT INTO t VALUES (3);\n"
	r, sink := newFileRunner(t, &config.Profile{})
	sum, err := r.RunFile(context.Background(), strings.NewReader(src), exec.FileRun{Name: "m.sql", Quiet: true})
	var se *exec.StmtError
	if !errors.As(err, &se) || se.Line != 3 {
		t.Fatalf("err %v", err)
	}
	if n := len(rec.got()); n != 2 || sum.Statements != 1 {
		t.Fatalf("ran %d statements, %d ok", n, sum.Statements)
	}
	if len(sink.msgs) != 2 || sink.msgs[0].Err == nil || !strings.Contains(sink.msgs[1].Info, "failed after 1 successful statement,") {
		t.Fatalf("messages %+v", sink.msgs)
	}
}

func TestRunFileStop(t *testing.T) {
	r, sink := newFileRunner(t, &config.Profile{})
	calls := 0
	var progress []exec.FileProgress
	_, err := r.RunFile(context.Background(), strings.NewReader(script(10)), exec.FileRun{Name: "s.sql", Quiet: true, Size: 1000,
		Stop:     func() bool { calls++; return calls > 3 },
		Progress: func(p exec.FileProgress) { progress = append(progress, p) }})
	if !errors.Is(err, exec.ErrStopped) || len(rec.got()) != 3 {
		t.Fatalf("err %v, ran %d", err, len(rec.got()))
	}
	if len(progress) != 3 || progress[2].Statements != 3 || progress[2].Line != 3 || progress[2].Size != 1000 {
		t.Fatalf("progress %+v", progress)
	}
	if !strings.Contains(sink.msgs[len(sink.msgs)-1].Info, "stopped (F8) after 3 statements") {
		t.Fatalf("summary %+v", sink.msgs)
	}
}

func TestRunFileConfirmsOnce(t *testing.T) {
	for _, yes := range []bool{true, false} {
		r, _ := newFileRunner(t, &config.Profile{ConfirmWrites: true})
		var asked []string
		r.Confirm = func(s string) bool { asked = append(asked, s); return yes }
		_, err := r.RunFile(context.Background(), strings.NewReader(script(5)), exec.FileRun{Name: "w.sql", Size: 2048, Quiet: true})
		if len(asked) != 1 || asked[0] != "-- all statements of w.sql (2.0 KB)" {
			t.Fatalf("asked %q", asked)
		}
		if yes && (err != nil || len(rec.got()) != 5) {
			t.Fatalf("yes: err %v, ran %d", err, len(rec.got()))
		}
		if !yes && (!errors.Is(err, exec.ErrDeclined) || len(rec.got()) != 0) {
			t.Fatalf("no: err %v, ran %d", err, len(rec.got()))
		}
		// Restored after the run: statement-wise confirmation again.
		if r.Confirm("x") != yes || len(asked) != 2 {
			t.Fatal("Confirm not restored")
		}
	}
}

func TestRunFileReadOnlyRejectsWrites(t *testing.T) {
	r, _ := newFileRunner(t, &config.Profile{ReadOnly: true, ConfirmWrites: true})
	r.Confirm = func(string) bool { t.Fatal("asked on a read-only profile"); return false }
	_, err := r.RunFile(context.Background(), strings.NewReader("SELECT 1;\nINSERT INTO t VALUES (1);\n"), exec.FileRun{Name: "r.sql", Quiet: true})
	if !errors.Is(err, exec.ErrReadOnly) || len(rec.got()) != 1 {
		t.Fatalf("err %v, ran %d", err, len(rec.got()))
	}
}

func TestRunFileMySQLDelimiter(t *testing.T) {
	body := strings.Repeat("  SET @x = @x + 1;\n", 3000)
	src := "DELIMITER //\nCREATE PROCEDURE p() BEGIN\n" + body + "END //\nDELIMITER ;\nCALL p();\n"
	r, _ := newFileRunner(t, &config.Profile{Driver: "filerun-my"})
	if _, err := r.RunFile(context.Background(), strings.NewReader(src), exec.FileRun{Name: "p.sql"}); err != nil {
		t.Fatal(err)
	}
	got := rec.got()
	if len(got) != 2 || !strings.HasSuffix(got[0], "END") || got[1] != "CALL p()" {
		t.Fatalf("got %d statements: %q", len(got), got[len(got)-1])
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB", 5 << 30: "5.0 GB"} {
		if got := exec.FormatBytes(n); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
