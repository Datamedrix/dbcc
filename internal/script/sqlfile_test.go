package script

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dbcc/internal/exec"
)

func TestSaveTextFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.sql")
	orig := "\xEF\xBB\xBFSELECT 1;\r\nSELECT 2;\r\n"
	os.WriteFile(p, []byte(orig), 0o640)
	text, f, err := ReadTextFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if text != "SELECT 1;\nSELECT 2;\n" {
		t.Fatalf("text %q", text)
	}
	f, err = SaveTextFile(text+"SELECT 3;\n", f, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != orig+"SELECT 3;\r\n" {
		t.Fatalf("saved %q", b)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o640 || f.Size != st.Size() {
		t.Fatalf("mode %v size %d/%d", st.Mode().Perm(), f.Size, st.Size())
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("temporary file left: %v", ents)
	}
}

func TestSaveTextFileChangedOnDisk(t *testing.T) {
	p := filepath.Join(t.TempDir(), "b.sql")
	os.WriteFile(p, []byte("SELECT 1;\n"), 0o600)
	text, f, err := ReadTextFile(p)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte("SELECT 'theirs';\n"), 0o600)
	later := time.Now().Add(2 * time.Second)
	os.Chtimes(p, later, later)
	if _, err := SaveTextFile(text, f, false); !errors.Is(err, ErrChangedOnDisk) {
		t.Fatalf("err %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "SELECT 'theirs';\n" {
		t.Fatalf("overwritten without force: %q", b)
	}
	if _, err := SaveTextFile(text, f, true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "SELECT 1;\n" {
		t.Fatalf("force: %q", b)
	}
}

func TestSaveTextFileKeepsSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.sql")
	link := filepath.Join(dir, "link.sql")
	os.WriteFile(real, []byte("x\n"), 0o600)
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	text, f, err := ReadTextFile(link)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SaveTextFile(text+"y\n", f, false); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("link replaced by a file")
	}
	if b, _ := os.ReadFile(real); string(b) != "x\ny\n" {
		t.Fatalf("target %q", b)
	}
}

func TestReadTextFileBinary(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.bin")
	os.WriteFile(p, []byte("a\x00b"), 0o600)
	if _, _, err := ReadTextFile(p); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("err %v", err)
	}
}

func TestProgressText(t *testing.T) {
	got := progressText("d.sql", execProgress(512<<20, 1<<30, 7, 99))
	if got != "source d.sql · 50 % of 1.0 GB · statement 7 · line 99" {
		t.Fatalf("%q", got)
	}
}

func execProgress(read, size int64, n, line int) exec.FileProgress {
	return exec.FileProgress{Read: read, Size: size, Statements: n, Line: line}
}
