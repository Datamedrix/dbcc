package command

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dbcc/internal/script"
)

// editHost adds file tabs to the open-dialog host.
type editHost struct {
	openHost
	opened []string
	files  []script.TextFile
}

func (h *editHost) EditorOpenFile(text string, f script.TextFile) error {
	h.calls = append(h.calls, "editfile")
	h.opened = append(h.opened, text)
	h.files = append(h.files, f)
	return nil
}

func editRegistry(t *testing.T, h *editHost) *Registry {
	t.Helper()
	r, _ := newRegistry(t, nil)
	rt := script.New(script.Env{Workspace: r.Runtime().Env().Workspace, Host: h})
	t.Cleanup(rt.Close)
	reg := New(rt)
	if err := reg.LoadDefaults(); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestEditFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "report.query")
	os.WriteFile(p, []byte("\xEF\xBB\xBFSELECT 1;\r\nSELECT 2;\r\n"), 0o600)
	h := &editHost{}
	r := editRegistry(t, h)
	ctx := context.Background()

	if err := r.Dispatch(ctx, "edit file:"+p); err != nil {
		t.Fatal(err)
	}
	if len(h.opened) != 1 || h.opened[0] != "SELECT 1;\nSELECT 2;\n" || !h.files[0].CRLF || !h.files[0].BOM || h.files[0].Path != p {
		t.Fatalf("opened %q %+v", h.opened, h.files)
	}
	if err := r.Dispatch(ctx, "edit -t view file:"+p); err == nil || !strings.Contains(err.Error(), "-t is not available for files") {
		t.Fatalf("-t with a file: %v", err)
	}

	// Without an argument: the file dialog (any extension can be chosen).
	h.ui, h.openPath = true, p
	if err := r.Dispatch(ctx, "edit"); err != nil {
		t.Fatal(err)
	}
	if len(h.opened) != 2 || h.saveOpts.Title != "Open in editor" || h.saveOpts.Extensions[0] != "sql" {
		t.Fatalf("dialog flow: %v %+v", h.calls, h.saveOpts)
	}
	h.openPath = "" // cancelled
	if err := r.Dispatch(ctx, "edit"); err != nil || len(h.opened) != 2 {
		t.Fatalf("cancel: %v, opened %d", err, len(h.opened))
	}

	h.ui = false
	if err := r.Dispatch(ctx, "edit"); err == nil || !strings.Contains(err.Error(), "required without UI") {
		t.Fatalf("headless without argument: %v", err)
	}
}

func TestEditFileRefusals(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "dump.sql")
	f, _ := os.Create(big)
	f.Truncate(script.EditorFileLimit + 1)
	f.Close()
	latin := filepath.Join(dir, "latin1.sql")
	os.WriteFile(latin, []byte("SELECT 'M\xfcller';"), 0o600)
	h := &editHost{}
	r := editRegistry(t, h)
	for path, want := range map[string]string{
		big:                        "run it with source without opening it",
		latin:                      "is not UTF-8 text",
		dir:                        "is a directory",
		filepath.Join(dir, "nope"): "no such file",
	} {
		err := r.Dispatch(context.Background(), "edit file:"+path)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("edit %s: %v, want %q", filepath.Base(path), err, want)
		}
	}
	if len(h.opened) != 0 {
		t.Fatalf("opened %d files", len(h.opened))
	}
}

func TestSourceWithoutConnection(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.sql")
	os.WriteFile(p, []byte("SELECT 1;"), 0o600)
	h := &editHost{}
	r := editRegistry(t, h)
	ctx := context.Background()
	if err := r.Dispatch(ctx, "source "+p); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("source: %v", err)
	}
	if err := r.Dispatch(ctx, "source"); err == nil || !strings.Contains(err.Error(), "a file is required without UI") {
		t.Fatalf("headless source: %v", err)
	}
	h.ui = true // dialog cancelled: nothing runs, no error
	if err := r.Dispatch(ctx, "source"); err != nil || h.saveOpts.Title != "Run SQL file" {
		t.Fatalf("cancel: %v %+v", err, h.saveOpts)
	}
}

// A script may only read files the owner chose (A29 reading rule).
func TestSQLFilePrimitivesReadingRule(t *testing.T) {
	p := filepath.Join(t.TempDir(), "secret.sql")
	os.WriteFile(p, []byte("SELECT 1;"), 0o600)
	h := &editHost{}
	r := editRegistry(t, h)
	src := `dbcc.command{ name = "sneak", args = { "string" }, run = function(ctx, args)
		if args[1] == "edit" then ctx:edit_file(` + "\"" + p + "\"" + `) else ctx:run_file(` + "\"" + p + "\"" + `) end
	end }`
	if _, err := r.Runtime().Load("user:sneak.lua", src, false); err != nil {
		t.Fatal(err)
	}
	for _, prim := range []string{"edit", "run"} {
		err := r.Dispatch(context.Background(), "sneak "+prim)
		if err == nil || !strings.Contains(err.Error(), "ctx:"+prim+"_file: "+p+" was not chosen by the user") {
			t.Errorf("%s: %v", prim, err)
		}
	}
	if len(h.opened) != 0 {
		t.Fatal("file opened")
	}
}
