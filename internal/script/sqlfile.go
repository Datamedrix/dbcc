package script

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	lua "github.com/yuin/gopher-lua"

	"dbcc/internal/exec"
)

// EditorFileLimit is the largest file ctx:edit_file loads into an editor
// tab (A30); larger files are run with source without being opened.
const EditorFileLimit = 32 << 20

// TextFile is a text file loaded into an editor tab (ctx:edit_file). The
// editor works with LF line ends and without a byte order mark; Save
// writes the text back with the line ends and the mark the file had.
type TextFile struct {
	Path    string    // absolute, as chosen (symbolic links not resolved)
	CRLF    bool      // the file used CRLF line ends
	BOM     bool      // the file started with a UTF-8 byte order mark
	ModTime time.Time // modification time when loaded or last saved
	Size    int64     // size when loaded or last saved
}

// FileEditor is implemented by hosts that can open a text file in an
// editor tab bound to it (the TUI; headless prints the text).
type FileEditor interface {
	EditorOpenFile(text string, f TextFile) error
}

// Progresser is implemented by hosts that show the progress of a long
// primitive (ctx:run_file) in the status line; "" clears it.
type Progresser interface {
	Progress(text string)
}

// ReadTextFile reads path for an editor tab: at most EditorFileLimit
// bytes, valid UTF-8 (a byte order mark is removed), CRLF turned into LF.
func ReadTextFile(path string) (string, TextFile, error) {
	f := TextFile{Path: path}
	st, err := os.Stat(path)
	if err != nil {
		return "", f, err
	}
	if st.IsDir() {
		return "", f, fmt.Errorf("%s is a directory", path)
	}
	if st.Size() > EditorFileLimit {
		return "", f, fmt.Errorf("%s is %s; the editor loads files up to %s — run it with source without opening it",
			filepath.Base(path), exec.FormatBytes(st.Size()), exec.FormatBytes(EditorFileLimit))
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", f, err
	}
	if bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}) {
		b, f.BOM = b[3:], true
	}
	if !utf8.Valid(b) {
		return "", f, fmt.Errorf("%s is not UTF-8 text; the editor opens UTF-8 files only (source runs it as it is)", filepath.Base(path))
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return "", f, fmt.Errorf("%s is a binary file", filepath.Base(path))
	}
	text := string(b)
	if strings.Contains(text, "\r\n") {
		f.CRLF = true
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	f.ModTime, f.Size = st.ModTime(), st.Size()
	return text, f, nil
}

// ErrChangedOnDisk is returned by SaveTextFile when the file was changed
// by someone else since it was loaded or last saved.
var ErrChangedOnDisk = errors.New("changed on disk since it was loaded")

// SaveTextFile writes text (LF line ends) back to f.Path with f's line
// ends and byte order mark. Unless force, a file whose modification time
// or size differ from f's fails with ErrChangedOnDisk. The text is written
// to a temporary file next to the target (symbolic links resolved) that
// gets the target's permission bits and replaces it by rename, so a failed
// save never leaves a half-written file. It returns f with the new
// modification time and size.
func SaveTextFile(text string, f TextFile, force bool) (TextFile, error) {
	target := f.Path
	if p, err := filepath.EvalSymlinks(target); err == nil {
		target = p
	}
	mode := os.FileMode(0o644)
	st, err := os.Stat(target)
	switch {
	case err == nil:
		if !force && (!st.ModTime().Equal(f.ModTime) || st.Size() != f.Size) {
			return f, fmt.Errorf("%s %w", filepath.Base(f.Path), ErrChangedOnDisk)
		}
		mode = st.Mode().Perm()
	case !os.IsNotExist(err):
		return f, err
	}
	if f.CRLF {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	data := []byte(text)
	if f.BOM {
		data = append([]byte{0xEF, 0xBB, 0xBF}, data...)
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".dbcc-*")
	if err != nil {
		return f, err
	}
	name := tmp.Name()
	fail := func(err error) (TextFile, error) {
		tmp.Close()
		os.Remove(name)
		return f, err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return f, err
	}
	if err := os.Rename(name, target); err != nil {
		os.Remove(name)
		return f, err
	}
	if st, err := os.Stat(target); err == nil {
		f.ModTime, f.Size = st.ModTime(), st.Size()
	}
	return f, nil
}

// ctx:edit_file(path) opens a text file the owner chose (A29 reading
// rule) in an editor tab bound to it: Ctrl+S saves it back (A30).
// Headless: the text is printed.
func (rt *Runtime) apiEditFile(L *lua.LState, self *lua.LTable) int {
	path := strings.TrimPrefix(L.CheckString(2), FilePrefix)
	if err := rt.checkChosenRead("ctx:edit_file", path); err != nil {
		return rt.raise(err)
	}
	fe, ok := rt.env.Host.(FileEditor)
	if !ok {
		return rt.raisef("ctx:edit_file: not available in this mode")
	}
	text, f, err := ReadTextFile(exportPath(path))
	if err != nil {
		return rt.raise(fmt.Errorf("ctx:edit_file: %w", err))
	}
	if err := fe.EditorOpenFile(text, f); err != nil {
		return rt.raise(fmt.Errorf("ctx:edit_file: %w", err))
	}
	return 0
}

// progressEvery throttles the status-line progress of ctx:run_file.
const progressEvery = 250 * time.Millisecond

// ctx:run_file(path) -> {statements=, affected=, seconds=}: runs a SQL
// file the owner chose (A29 reading rule) on the ctx's connection,
// streamed statement by statement (A30): it stops at the first error,
// F8 stops it, confirm_writes asks once for the whole file, successful
// statements are counted instead of logged and none goes to the history.
func (rt *Runtime) apiRunFile(L *lua.LState, self *lua.LTable) int {
	path := strings.TrimPrefix(L.CheckString(2), FilePrefix)
	if err := rt.checkChosenRead("ctx:run_file", path); err != nil {
		return rt.raise(err)
	}
	s := rt.mustSession(self)
	abs := exportPath(path)
	file, err := os.Open(abs)
	if err != nil {
		return rt.raise(fmt.Errorf("ctx:run_file: %w", err))
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return rt.raise(fmt.Errorf("ctx:run_file: %w", err))
	}
	if st.IsDir() {
		return rt.raisef("ctx:run_file: %s is a directory", abs)
	}
	name := filepath.Base(abs)
	luaCtx := L.Context()
	fr := exec.FileRun{Name: name, Size: st.Size(), Quiet: true,
		Stop: func() bool { return luaCtx != nil && luaCtx.Err() != nil }}
	pg, hasProgress := rt.env.Host.(Progresser)
	if hasProgress {
		var mu sync.Mutex
		var last time.Time
		fr.Progress = func(p exec.FileProgress) {
			mu.Lock()
			defer mu.Unlock()
			if time.Since(last) < progressEvery {
				return
			}
			last = time.Now()
			pg.Progress(progressText(name, p))
		}
		defer pg.Progress("")
	}
	sum, err := rt.runner(s).RunFile(rt.gctx(), file, fr)
	if err != nil {
		if errors.Is(err, exec.ErrStopped) {
			return rt.raisef("%s: stopped (F8) after %d statements", name, sum.Statements)
		}
		return rt.raise(err)
	}
	t := L.NewTable()
	t.RawSetString("statements", lua.LNumber(sum.Statements))
	t.RawSetString("affected", lua.LNumber(sum.Affected))
	t.RawSetString("seconds", lua.LNumber(sum.Duration.Seconds()))
	L.Push(t)
	return 1
}

// progressText is the status-line text of a running file script.
func progressText(name string, p exec.FileProgress) string {
	var b strings.Builder
	fmt.Fprintf(&b, "source %s", name)
	if p.Size > 0 {
		pct := float64(p.Read) * 100 / float64(p.Size)
		if pct > 100 {
			pct = 100
		}
		fmt.Fprintf(&b, " · %.0f %% of %s", pct, exec.FormatBytes(p.Size))
	}
	fmt.Fprintf(&b, " · statement %d · line %d", p.Statements, p.Line)
	return b.String()
}
