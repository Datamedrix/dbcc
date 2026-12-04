package sqltext

import (
	"io"
	"strings"
)

// defaultStreamChunk is the read size of Stream.
const defaultStreamChunk = 1 << 20

// Stream reads a script from r and calls fn for every statement in order,
// exactly as sp.Split would return them for the whole input: same Text,
// Line, Count; Start/End are byte offsets in the whole input. last is true
// for the final statement of the input. Memory is bounded by the largest
// statement plus one read chunk. Returns the first read error, splitter
// error (e.g. MSSQL "GO 0" with its line number, as Split reports it for
// the whole input), or fn's error unchanged (and stops reading).
//
// On a splitter error the statements before the offending one have already
// been passed to fn (with last false); Split on the whole input would have
// returned none. A read error is returned at once; statements still in the
// buffer are not delivered.
//
// In detail, the buffer holds the unfinished statement plus at most
// max(chunk, its size) newly read bytes (it doubles while one statement
// grows, so a huge statement is rescanned O(log n) times), and one
// complete statement is held back until it is known whether it is the last.
// Text never refers to the read buffer.
//
// The package's splitters (*MySQL, *Postgres, *MSSQL) resume at clean
// token boundaries with their full lexer state (for MySQL the delimiter
// set by DELIMITER lines, for MySQL and Postgres the line of the previous
// delimiter, on which comments are remarks), so the result is identical to
// Split. Any other
// Splitter is split chunk-wise on the assumption that a statement which is
// followed by another one in the buffer is complete and that splitting can
// restart at the start of the following statement; if its Split fails on
// an incomplete buffer, Stream reads on and only reports the error at the
// end of the input (buffering everything in that case).
func Stream(sp Splitter, r io.Reader, fn func(st Statement, last bool) error) error {
	return stream(sp, r, defaultStreamChunk, fn, nil)
}

// resumeState is the splitter state at the start of a chunk of a script.
type resumeState struct {
	line      int    // 1-based line number of the chunk's first byte
	midLine   bool   // the chunk does not start at the start of a line
	delimLine int    // MySQL, Postgres: line of the previous delimiter, 0 if none (comments on it are remarks)
	delim     string // MySQL: the delimiter in effect ("" means ";")
}

// chunkResult is what a chunkSplitter finds in one chunk.
//
// A checkpoint is a token start at which no statement is pending and from
// which splitting can resume with state next and give the same tokens and
// statements as splitting the whole input. Every token before it is
// followed by at least one more token in the chunk, so the lexer's
// lookahead never reached the end of the chunk there; tokens that run to
// the end of the chunk (unterminated strings and comments, a GO line
// without its line break, a partial delimiter) always lie after the last
// checkpoint. Whether a position is a checkpoint depends only on the tokens
// before it, never on the token at it, which may itself be cut off ("-"
// that becomes "--", "G" that becomes a GO line). Statements that start
// before cut are therefore complete.
type chunkResult struct {
	stmts  []Statement // Start/End relative to the chunk, Line absolute
	cut    int         // last checkpoint, or 0 if there is none after offset 0
	next   resumeState // state at cut
	err    error       // splitter error (MSSQL GO count)
	errPos int         // chunk offset of the error's directive
}

// chunkSplitter is implemented by the package's splitters.
type chunkSplitter interface {
	splitChunk(src string, st resumeState) chunkResult
}

// streamer delivers statements to fn, holding the latest one back until it
// is known whether it is the last.
type streamer struct {
	fn         func(Statement, bool) error
	pending    Statement
	hasPending bool
}

func (s *streamer) push(st Statement) error {
	st.Text = strings.Clone(st.Text) // do not pin the read buffer
	if s.hasPending {
		if err := s.fn(s.pending, false); err != nil {
			return err
		}
	}
	s.pending, s.hasPending = st, true
	return nil
}

func (s *streamer) flush(last bool) error {
	if !s.hasPending {
		return nil
	}
	s.hasPending = false
	return s.fn(s.pending, last)
}

// stream implements Stream with a configurable read size. If maxBuf is not
// nil it receives the largest buffer capacity used.
func stream(sp Splitter, r io.Reader, chunk int, fn func(Statement, bool) error, maxBuf *int) error {
	if chunk < 1 {
		chunk = 1
	}
	cs, _ := sp.(chunkSplitter)
	out := &streamer{fn: fn}
	var buf []byte
	base := 0 // offset of buf[0] in the whole input
	st := resumeState{line: 1}
	eof := false
	for {
		// Read at least as much as the buffer already holds, so that a
		// huge statement is rescanned only O(log n) times.
		need := max(chunk, len(buf))
		if cap(buf)-len(buf) < need {
			nb := make([]byte, len(buf), len(buf)+need)
			copy(nb, buf)
			buf = nb
		}
		if maxBuf != nil && cap(buf) > *maxBuf {
			*maxBuf = cap(buf)
		}
		for added, empty := 0, 0; added < need && !eof; {
			n, err := r.Read(buf[len(buf):cap(buf)])
			buf = buf[:len(buf)+n]
			added += n
			if n == 0 && err == nil {
				if empty++; empty >= 100 {
					return io.ErrNoProgress
				}
			}
			if err == io.EOF {
				eof = true
			} else if err != nil {
				return err
			}
		}

		src := string(buf)
		var res chunkResult
		if cs != nil {
			res = cs.splitChunk(src, st)
		} else {
			res = splitForeignChunk(sp, src, st, eof)
		}
		cut := res.cut
		if eof {
			cut = len(src)
		}
		if res.err != nil && (eof || res.errPos < res.cut) {
			for _, x := range res.stmts {
				if x.End > res.errPos {
					break
				}
				if err := out.push(shiftStatement(x, base)); err != nil {
					return err
				}
			}
			if err := out.flush(false); err != nil {
				return err
			}
			return res.err
		}
		for _, x := range res.stmts {
			if x.Start >= cut {
				break
			}
			if err := out.push(shiftStatement(x, base)); err != nil {
				return err
			}
		}
		if eof {
			return out.flush(true)
		}
		if cut > 0 {
			n := copy(buf, buf[cut:])
			buf = buf[:n]
			base += cut
			st = res.next
			// Give back the memory of an exceptionally large statement.
			if c := cap(buf); c > 4*chunk && len(buf) < c/4 {
				nb := make([]byte, len(buf), max(2*chunk, 2*len(buf)))
				copy(nb, buf)
				buf = nb
			}
		}
	}
}

func shiftStatement(st Statement, base int) Statement {
	st.Start += base
	st.End += base
	return st
}

// splitForeignChunk splits a chunk with a Splitter of another package: all
// statements but the last are taken as complete and the chunk is cut at the
// start of the last one. A Split error before the end of the input asks for
// more data.
func splitForeignChunk(sp Splitter, src string, st resumeState, eof bool) chunkResult {
	stmts, err := sp.Split(src)
	if err != nil {
		if eof {
			return chunkResult{err: err}
		}
		return chunkResult{}
	}
	for i := range stmts {
		stmts[i].Line += st.line - 1
	}
	res := chunkResult{stmts: stmts}
	if n := len(stmts); n >= 2 && stmts[n-1].Start > 0 {
		res.cut = stmts[n-1].Start
		res.next = resumeState{line: stmts[n-1].Line}
	}
	return res
}
