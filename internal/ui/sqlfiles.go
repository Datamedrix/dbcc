package ui

import (
	"errors"
	"path/filepath"
	"time"

	"dbcc/internal/exec"
	"dbcc/internal/script"
	"dbcc/internal/ui/editor"
)

// EditorOpenFile opens a text file in a file tab bound to it (edit
// file:path, Alt+L; A30). A file that is already open is focused, keeping
// its unsaved changes.
func (h *host) EditorOpenFile(text string, f script.TextFile) error {
	h.a.ui(func() {
		file := f
		h.a.editors.OpenFile("file:"+f.Path, filepath.Base(f.Path), text, &file)
		h.a.tv.SetFocus(h.a.editors)
	})
	return nil
}

// Progress shows the progress of a source run in the status line ("" clears
// it). It is called from the worker.
func (h *host) Progress(text string) {
	a := h.a
	a.mu.Lock()
	a.progress = text
	a.mu.Unlock()
	a.tv.QueueUpdateDraw(a.updateStatus)
}

// saveTab saves a file tab to its file (Ctrl+S). If the file was changed on
// disk since it was loaded, the owner is asked before it is overwritten.
// Scratches are saved automatically; object tabs are saved by Run all.
func (a *App) saveTab(tab *editor.Tab) {
	if tab == nil {
		return
	}
	switch tab.Kind {
	case editor.KindScratch:
		a.note("scratches are saved automatically")
		return
	case editor.KindObject:
		a.note("Run all (F6) saves " + tab.Title + " to the database")
		return
	}
	f, ok := tab.Object.(*script.TextFile)
	if !ok {
		return
	}
	save := func(force bool) error {
		nf, err := script.SaveTextFile(tab.Editor.Text(), *f, force)
		if err != nil {
			return err
		}
		*f = nf
		tab.Editor.SetClean()
		a.log.Add(exec.Message{Time: time.Now(), Info: "saved " + f.Path, Affected: -1, Returned: -1})
		return nil
	}
	fail := func(err error) {
		a.modalButtons("confirm", "Saving "+tab.Title+" failed:\n\n"+err.Error(), []string{"OK"}, func(int) {})
	}
	err := save(false)
	switch {
	case err == nil:
	case errors.Is(err, script.ErrChangedOnDisk):
		a.confirmUI(tab.Title+" was changed on disk since it was loaded.\n\nOverwrite it with the editor's text?", func() {
			if err := save(true); err != nil {
				fail(err)
			}
		})
	default:
		fail(err)
	}
}

// note writes a hint to the message log (UI goroutine: host.Message would
// wait for the UI goroutine itself).
func (a *App) note(text string) {
	a.lastErr = ""
	a.log.Add(exec.Message{Time: time.Now(), Info: text, Affected: -1, Returned: -1})
}
