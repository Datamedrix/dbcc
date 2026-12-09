package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"dbcc/internal/dialect"
	"dbcc/internal/dialect/mysql"
	"dbcc/internal/meta"
	"dbcc/internal/ui/form"
)

type stubFormBackend struct{ form.Backend }

func (stubFormBackend) Dialect() dialect.Dialect { return &mysql.MySQL{} }

// footerLine returns the bottom screen line.
func footerLine(t *testing.T, a *App, scr tcell.SimulationScreen) string {
	t.Helper()
	ch := make(chan string, 1)
	a.tv.QueueUpdate(func() { l := screenText(scr); ch <- l[len(l)-1] })
	return <-ch
}

func TestFooterShowsFormKeys(t *testing.T) {
	a, scr, stop := startApp(t, emptyConfig(), Options{NoSplash: true})
	defer stop()
	waitFor(t, a, scr, "1Help", 2*time.Second)
	a.tv.QueueUpdate(func() {
		tbl := &meta.Table{Path: meta.Path{Database: "d", Object: "t"}, Kind: meta.KindTable,
			Columns: []meta.Column{{Name: "name", DataType: "varchar(20)"}}}
		f := form.New(form.Options{Table: tbl, Mode: form.ModeNew, Backend: stubFormBackend{},
			KeyAction: func(ev *tcell.EventKey) string { return a.keymap.Action(PaneForm, ev) }})
		a.rowForm = f
		a.modal("form", f, 80, 20)
	})
	waitFor(t, a, scr, "2Save", 2*time.Second)
	line := footerLine(t, a, scr)
	for _, bad := range []string{"Conn", "Cancel", "Quit", "Help"} {
		if strings.Contains(line, bad) {
			t.Errorf("form footer shows %q: %q", bad, line)
		}
	}
	for _, want := range []string{"2Save", "4Editor", "6Save+N"} {
		if !strings.Contains(line, want) {
			t.Errorf("form footer lacks %q: %q", want, line)
		}
	}
	scr.InjectKey(tcell.KeyF4, 0, tcell.ModNone) // multi-line editor
	waitFor(t, a, scr, "2Apply", 2*time.Second)
	if line = footerLine(t, a, scr); !strings.Contains(line, "4Apply") || strings.Contains(line, "Save") {
		t.Errorf("editor footer: %q", line)
	}
}
