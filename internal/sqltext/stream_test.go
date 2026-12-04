package sqltext

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

// streamAll runs stream and collects the statements and their last flags.
func streamAll(sp Splitter, r io.Reader, chunk int) ([]Statement, []bool, error) {
	var stmts []Statement
	var lasts []bool
	err := stream(sp, r, chunk, func(st Statement, last bool) error {
		stmts = append(stmts, st)
		lasts = append(lasts, last)
		return nil
	}, nil)
	return stmts, lasts, err
}

var streamChunks = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 64, defaultStreamChunk}

// streamReaders wrap the input in readers with different read patterns.
var streamReaders = []struct {
	name string
	wrap func(string) io.Reader
}{
	{"plain", func(s string) io.Reader { return strings.NewReader(s) }},
	{"onebyte", func(s string) io.Reader { return iotest.OneByteReader(strings.NewReader(s)) }},
	{"half", func(s string) io.Reader { return iotest.HalfReader(strings.NewReader(s)) }},
	{"dataerr", func(s string) io.Reader { return iotest.DataErrReader(strings.NewReader(s)) }},
}

// checkStream asserts that streaming src gives exactly sp.Split(src) for
// every chunk size and reader, or the same error.
func checkStream(t *testing.T, sp Splitter, src string) {
	t.Helper()
	want, wantErr := sp.Split(src)
	var errPrefix []Statement // statements delivered before an error
	first := true
	for _, rd := range streamReaders {
		for _, chunk := range streamChunks {
			got, lasts, err := streamAll(sp, rd.wrap(src), chunk)
			where := fmt.Sprintf("%s/chunk=%d src=%q", rd.name, chunk, src)
			if wantErr != nil {
				if err == nil || err.Error() != wantErr.Error() {
					t.Fatalf("%s: err = %v, want %v", where, err, wantErr)
				}
				for i, l := range lasts {
					if l {
						t.Errorf("%s: last set on statement %d before an error", where, i)
					}
				}
				if first {
					errPrefix, first = got, false
				} else if !reflect.DeepEqual(got, errPrefix) {
					t.Fatalf("%s: statements before the error differ:\n got  %+v\n want %+v", where, got, errPrefix)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s: unexpected error %v", where, err)
			}
			if len(got) == 0 && len(want) == 0 {
				continue
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s:\n got  %+v\n want %+v", where, got, want)
			}
			for i, l := range lasts {
				if l != (i == len(lasts)-1) {
					t.Fatalf("%s: last = %v on statement %d of %d", where, l, i, len(lasts))
				}
			}
		}
	}
	if wantErr != nil {
		// Whatever was delivered must be a prefix of the statements that
		// precede the error in the input.
		for _, st := range errPrefix {
			if src[st.Start:st.Start+len(st.Text)] != st.Text {
				t.Errorf("statement before error not at its offset: %+v", st)
			}
		}
	}
}

// streamNastyMySQL and friends add cases on top of the Split test tables.
var streamNastyMySQL = []string{
	"-- header\r\nSELECT 1;\r\n\r\nDELIMITER $$\r\nCREATE PROCEDURE p()\r\nBEGIN\r\n  SELECT 2;\r\nEND$$\r\nDELIMITER ;\r\n  SELECT 3",
	"SELECT 1;\nDELIMITER $$\nSELECT 2; SELECT 3$$\nSELECT 4$$\nDELIMITER //\nSELECT 5$$//\nDELIMITER ;\nSELECT 6;",
	"SELECT 1; delimiter $$\nSELECT 2;",        // not at line start
	"SELECT 1;  \t delimiter $$\nSELECT 2;",    // blanks before, still not at line start
	"SELECT 1;\n  \t delimiter $$\nSELECT 2$$", // at line start after blanks
	"SELECT 1; -- remark\nSELECT 2; # remark\n/* own */ SELECT 3;",
	"SELECT 1;    -- remark after blanks\n\n-- kept\nSELECT 2",
	"SELECT 'unterminated;\nSELECT 2;",
	"SELECT 1; SELECT `x;",
	"SELECT 1;\n-- only a comment at the end\n",
	"SELECT 1;\n/* unterminated comment ; ;",
	"SELECT 1;\n;\n;\n-- c\n;\nSELECT 2",
	"DELIMITER ;;\nSELECT 1;; SELECT 2;;\nDELIMITER ;\nSELECT 3;",
	"DELIMITER $$\nSELECT 1$$\nDELIMITER",
	"DELIMITER $$\nSELECT 1$$\nDELIMITER ;",
	"DELIMITER $$\nSELECT 1$",
	"DELIMITER 'a b'\nSELECT 1a bSELECT 2a b",
	"SELECT 1e+5; SELECT 0x1F; SELECT 1abc; SELECT 1.5e-3;",
	"SELECT 1 --x;\nSELECT 2 -- y;\n;SELECT 3 --",
	"/*!40101 SET x=1 */;\n/*!40101 SET y=2 */;\n",
	"SELECT 1;\r\nDELIMITER //\r\nSELECT 2//\r\nDELIMITER ;\r\nSELECT 3;\r\n",
	"\n\n\n   \n",
	"SELECT " + strings.Repeat("a, ", 200) + "1; SELECT 2; " + strings.Repeat("-- c\n", 50) + "SELECT 3",
	"delimiter\t$$\nselect 1$$\ndelimiter ;\nselect 2;",
	"SELECT @a; SELECT @@b; SET @x := 1;",
}

var streamNastyPostgres = []string{
	"-- header\r\nSELECT 1;\r\n\r\nCREATE FUNCTION f() RETURNS int AS $$\r\nSELECT 2;\r\n$$ LANGUAGE sql;\r\n  SELECT 3",
	"SELECT $$a;b$$; SELECT $tag$ $$ ; $tag$; SELECT $1;",
	"SELECT $a$ unterminated; SELECT 2;",
	"CREATE FUNCTION f() RETURNS int LANGUAGE sql BEGIN ATOMIC SELECT 1; SELECT CASE WHEN true THEN 2 END; END; SELECT 3; CREATE PROCEDURE p() BEGIN ATOMIC INSERT INTO t VALUES (1); END;",
	"SELECT /* a /* b ; */ c ; */ 1; SELECT 2;",
	"SELECT 1; /* unterminated /* nested */ ;",
	"SELECT 'it''s;'; SELECT E'\\';'; SELECT 3",
	"SELECT 1; -- remark\nSELECT 2;\n-- kept\nSELECT 3; -- remark at end",
	"SELECT (1; 2); SELECT 3;",
	"SELECT 1;\n-- only a comment at the end\n",
	"SELECT 1;\r\nSELECT 2;\r\n",
	"SELECT 1e+5, 0x1F, 1_000, 1..2; SELECT 2",
	"SELECT a::int, b->>'x', c @> d; SELECT 2",
	"SELECT " + strings.Repeat("x || ", 300) + "1; SELECT 2",
	"",
}

var streamNastyMSSQL = []string{
	"-- header\n\nSELECT 1\nGO 2 -- twice\n\n\nUPDATE t\n  SET a = 1\ngo\n",
	"SELECT 1\nGO\nGOTO x\nGO\nSELECT 2\nGO 3\n",
	"SELECT 1\r\nGO\r\nSELECT 2\r\nGO 2\r\n",
	"SELECT 1\nGO 0\nSELECT 2\n",
	"SELECT 1\nGO\nSELECT 2\nGO\nSELECT 3\nGO 99999999999\nSELECT 4\nGO 0\n",
	"SELECT 1\nGO 0",
	"SELECT 1\nGO 1\nSELECT 2\nGO 12\nSELECT 3\nGO 10x\nSELECT 4\nGO",
	"SELECT 1 GO\n  GO\nSELECT 2",
	"SELECT 'abc\nGO\n",
	"SELECT 1 /* /* */\nGO\n*/\nGO\n-- trailing comment\n",
	"GO\nGO\n\nGO\n",
	"SELECT [a\nGO\n]\nGO\nSELECT \"b\nGO\n\"",
	"SELECT 1\nGO -- c\n-- next\nSELECT 2\nGO--x\n",
	"SELECT " + strings.Repeat("1 + ", 300) + "1\nGO\nSELECT 2",
	"",
}

func TestStreamMySQL(t *testing.T) {
	var srcs []string
	for _, tt := range mysqlSplitTests {
		srcs = append(srcs, tt.src)
	}
	for _, src := range append(srcs, streamNastyMySQL...) {
		checkStream(t, NewMySQL(), src)
	}
}

func TestStreamPostgres(t *testing.T) {
	var srcs []string
	for _, tt := range postgresSplitTests {
		srcs = append(srcs, tt.src)
	}
	for _, src := range append(srcs, streamNastyPostgres...) {
		checkStream(t, NewPostgres(), src)
	}
}

func TestStreamMSSQL(t *testing.T) {
	var srcs []string
	for _, tt := range mssqlSplitTests {
		srcs = append(srcs, tt.src)
	}
	srcs = append(srcs, "SELECT 1\nGO 0\n", "SELECT 1\nGO 99999999999\n")
	for _, src := range append(srcs, streamNastyMSSQL...) {
		checkStream(t, NewMSSQL(), src)
		checkStream(t, &MSSQL{Cursor: CursorBatch}, src)
	}
}

// TestStreamMSSQLErrorLine checks that the error names the line in the
// whole input and that the batches before it are delivered.
func TestStreamMSSQLErrorLine(t *testing.T) {
	src := strings.Repeat("SELECT 1\nGO\n", 50) + "SELECT 2\nGO 0\nSELECT 3\n"
	got, lasts, err := streamAll(NewMSSQL(), strings.NewReader(src), 7)
	if err == nil || !strings.Contains(err.Error(), "line 102:") {
		t.Fatalf("err = %v, want line 102", err)
	}
	if len(got) != 50 {
		t.Errorf("delivered %d batches before the error, want 50", len(got))
	}
	for i, l := range lasts {
		if l {
			t.Errorf("last set on batch %d", i)
		}
	}
}

// streamFragments are the building blocks of the random scripts.
var streamFragments = map[string][]string{
	"mysql": {
		"SELECT 1", ";", ";", " ", "\n", "\r\n", "\t", "'a;b'", "'", "\"", "`", "\\", "--", "-- c", "-", "#", "/*", "*/", "/*!40101 x */",
		"DELIMITER $$\n", "delimiter //\n", "DELIMITER ;\n", "DELIMITER ;;\n", "DELIMITER", "$$", "$", "//", "/", ";;",
		"x", "1e", "+5", "0x", "1F", "@", "@@v", "?", "<=", ">", "BEGIN", "END",
	},
	"postgres": {
		"SELECT 1", ";", ";", " ", "\n", "\r\n", "'a;b'", "'", "E'", "\\", "\"", "--", "-- c", "-", "/*", "*/", "$$", "$t$", "$", "t", "$1",
		"(", ")", "CREATE", "OR", "REPLACE", "FUNCTION", "PROCEDURE", "BEGIN", "ATOMIC", "CASE", "END", "x", "1", ".", "e", "::", "?",
	},
	"mssql": {
		"SELECT 1", ";", " ", "\n", "\n", "\r\n", "\t", "GO", "go", "GO 2", "GO 0", "GO 10", "GO x", " -- c", "'a'", "'", "N'", "\"", "[", "]",
		"--", "-", "/*", "*/", "/", "*", "@v", "@@v", "#t", "0x1", "TO", "1", "x",
	},
}

// TestStreamRandom compares Stream with Split on random scripts built from
// lexically interesting fragments, to catch chunk boundaries the
// hand-written cases miss.
func TestStreamRandom(t *testing.T) {
	splitters := map[string]Splitter{"mysql": NewMySQL(), "postgres": NewPostgres(), "mssql": NewMSSQL()}
	n := 3000
	if testing.Short() {
		n = 200
	}
	rng := rand.New(rand.NewSource(1))
	for _, name := range []string{"mysql", "postgres", "mssql"} {
		sp, frags := splitters[name], streamFragments[name]
		for i := 0; i < n; i++ {
			var b strings.Builder
			for k := rng.Intn(40); k >= 0; k-- {
				b.WriteString(frags[rng.Intn(len(frags))])
			}
			src := b.String()
			want, wantErr := sp.Split(src)
			for _, chunk := range []int{1, 2, 3, 5, 8, 13} {
				got, lasts, err := streamAll(sp, iotest.HalfReader(strings.NewReader(src)), chunk)
				if (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
					t.Fatalf("%s chunk=%d src=%q: err = %v, want %v", name, chunk, src, err, wantErr)
				}
				if wantErr != nil {
					continue
				}
				if len(got) != len(want) || (len(want) > 0 && !reflect.DeepEqual(got, want)) {
					t.Fatalf("%s chunk=%d src=%q:\n got  %+v\n want %+v", name, chunk, src, got, want)
				}
				for j, l := range lasts {
					if l != (j == len(lasts)-1) {
						t.Fatalf("%s chunk=%d src=%q: bad last flags %v", name, chunk, src, lasts)
					}
				}
			}
		}
	}
}

// foreign hides the chunkSplitter implementation, so Stream uses the
// generic fallback.
type foreign struct{ Splitter }

func TestStreamForeignSplitter(t *testing.T) {
	srcs := []string{
		"", "SELECT 1", "SELECT 1;", "SELECT 1; SELECT 2;\nSELECT 3\n",
		"-- a\nSELECT 1;\n\n-- b\nSELECT 2; SELECT 'x;y';\r\nSELECT 4",
		"SELECT " + strings.Repeat("a, ", 100) + "1; SELECT 2",
	}
	for _, src := range srcs {
		checkStream(t, foreign{NewPostgres()}, src)
	}
	for _, src := range []string{"SELECT 1\nGO\nSELECT 2\nGO 3\nSELECT 3", "SELECT 1\nGO 0\nSELECT 2\nGO\n"} {
		want, wantErr := NewMSSQL().Split(src)
		for _, chunk := range []int{1, 4, 64} {
			got, _, err := streamAll(foreign{NewMSSQL()}, strings.NewReader(src), chunk)
			if wantErr != nil {
				if err == nil || err.Error() != wantErr.Error() {
					t.Errorf("chunk=%d %q: err = %v, want %v", chunk, src, err, wantErr)
				}
				continue
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("chunk=%d %q:\n got  %+v %v\n want %+v", chunk, src, got, err, want)
			}
		}
	}
}

func TestStreamCallbackError(t *testing.T) {
	stop := errors.New("stop")
	src := strings.Repeat("SELECT 1;\n", 1000)
	r := &countingReader{r: strings.NewReader(src)}
	calls := 0
	err := stream(NewMySQL(), r, 16, func(st Statement, last bool) error {
		calls++
		if calls == 3 {
			return stop
		}
		return nil
	}, nil)
	if err != stop {
		t.Fatalf("err = %v, want the callback's error unchanged", err)
	}
	if calls != 3 {
		t.Errorf("fn called %d times after returning an error", calls)
	}
	if r.n > 200 {
		t.Errorf("read %d bytes, want reading to stop early", r.n)
	}
}

func TestStreamReadError(t *testing.T) {
	boom := errors.New("boom")
	r := io.MultiReader(strings.NewReader("SELECT 1; SELECT 2; SELECT 3;"), iotest.ErrReader(boom))
	var n int
	err := stream(NewPostgres(), r, 8, func(Statement, bool) error { n++; return nil }, nil)
	if err != boom {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// genReader produces n repetitions of a statement without holding the
// whole script in memory.
type genReader struct {
	unit []byte
	left int // repetitions left
	cur  []byte
}

func (g *genReader) Read(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		if len(g.cur) == 0 {
			if g.left == 0 {
				if total == 0 {
					return 0, io.EOF
				}
				break
			}
			g.left--
			g.cur = g.unit
		}
		n := copy(p, g.cur)
		g.cur, p, total = g.cur[n:], p[n:], total+n
	}
	return total, nil
}

// TestStreamBoundedMemory streams generated scripts of up to 50 MB and checks
// that the read buffer stays far below the input size, including across a
// statement much larger than the read chunk.
func TestStreamBoundedMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("large input")
	}
	cases := []struct {
		name string
		sp   Splitter
		size int
		unit string
	}{
		{"mysql", NewMySQL(), 50 << 20, "INSERT INTO t VALUES (1, 'a;b', \"c\"), (2, 'd', `e`); -- note\n"},
		{"mysql delimiter", NewMySQL(), 10 << 20, "DELIMITER $$\nCREATE PROCEDURE p() BEGIN SELECT 1; END$$\nDELIMITER ;\n"},
		{"postgres", NewPostgres(), 10 << 20, "INSERT INTO t VALUES (1, 'a;b', $$c;$$); /* c */\n"},
		{"mssql", NewMSSQL(), 10 << 20, "INSERT INTO t VALUES (1, 'a');\nGO\n"},
	}
	const chunk = 64 << 10
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reps := tc.size / len(tc.unit)
			want := 0
			if st, _ := tc.sp.Split(tc.unit + tc.unit); len(st) > 0 {
				want = reps * len(st) / 2
			}
			var maxBuf, n, lastLine int
			err := stream(tc.sp, &genReader{unit: []byte(tc.unit), left: reps}, chunk, func(st Statement, last bool) error {
				n++
				lastLine = st.Line
				return nil
			}, &maxBuf)
			if err != nil {
				t.Fatal(err)
			}
			if n != want {
				t.Errorf("got %d statements, want %d", n, want)
			}
			if lastLine <= 1 {
				t.Errorf("last line = %d", lastLine)
			}
			if maxBuf > 4*chunk {
				t.Errorf("max buffer %d bytes for %d bytes of input (chunk %d)", maxBuf, reps*len(tc.unit), chunk)
			}
		})
	}

	// One 8 MB statement between small ones: the buffer grows to hold it
	// (and no more than about twice its size), then shrinks again.
	big := "SELECT '" + strings.Repeat("x", 8<<20) + "';\n"
	small := strings.Repeat("SELECT 1;\n", 100000)
	src := small + big + small
	var maxBuf, n int
	var bigText int
	err := stream(NewMySQL(), strings.NewReader(src), chunk, func(st Statement, last bool) error {
		n++
		bigText = max(bigText, len(st.Text))
		return nil
	}, &maxBuf)
	if err != nil {
		t.Fatal(err)
	}
	if n != 200001 || bigText != len(big)-2 {
		t.Errorf("got %d statements, largest %d bytes", n, bigText)
	}
	if maxBuf > 3*len(big) {
		t.Errorf("max buffer %d for a %d byte statement", maxBuf, len(big))
	}
}

func BenchmarkStreamMySQL(b *testing.B) {
	src := bytes.Repeat([]byte("INSERT INTO t VALUES (1, 'a;b', \"c\"), (2, 'd', `e`); -- note\n"), 100000)
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		if err := Stream(NewMySQL(), bytes.NewReader(src), func(Statement, bool) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSplitMySQL is the baseline for BenchmarkStreamMySQL.
func BenchmarkSplitMySQL(b *testing.B) {
	src := strings.Repeat("INSERT INTO t VALUES (1, 'a;b', \"c\"), (2, 'd', `e`); -- note\n", 100000)
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		if _, err := NewMySQL().Split(src); err != nil {
			b.Fatal(err)
		}
	}
}
