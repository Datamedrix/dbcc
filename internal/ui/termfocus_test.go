package ui

import (
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

// From the focused terminal the other panes can be reached.
func TestTerminalLeavesToPanes(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	a, scr, stop := startApp(t, emptyConfig(), Options{NoSplash: true})
	defer stop()
	waitFor(t, a, scr, "6RunAll", 2*time.Second)
	pane := func() string {
		ch := make(chan string, 1)
		a.tv.QueueUpdate(func() { ch <- a.pane() })
		return <-ch
	}
	for _, c := range []struct {
		key  tcell.Key
		want string
		r    rune
	}{{tcell.KeyF1, PaneTree, 0}, {tcell.KeyF2, PaneEditor, 0}, {tcell.KeyF3, PaneGrid, 0},
		{tcell.KeyRune, PaneTree, '1'}, {tcell.KeyRune, PaneEditor, '2'}, {tcell.KeyRune, PaneGrid, '3'}, {tcell.KeyRune, PaneCmd, '4'}} {
		scr.InjectKey(tcell.KeyRune, 't', tcell.ModAlt)
		waitFor(t, a, scr, "TERMINAL", 3*time.Second)
		scr.InjectKey(c.key, c.r, tcell.ModAlt)
		time.Sleep(100 * time.Millisecond)
		if got := pane(); got != c.want {
			t.Fatalf("Alt+%v %q from the terminal: focus %s, want %s", c.key, c.r, got, c.want)
		}
	}
	// Alt+4 from the terminal's full screen ends it: the command line is visible.
	scr.InjectKey(tcell.KeyRune, 't', tcell.ModAlt)
	waitFor(t, a, scr, "TERMINAL", 3*time.Second)
	scr.InjectKey(tcell.KeyRune, 'm', tcell.ModAlt)
	waitFor(t, a, scr, "dbcc ▸ Terminal", 3*time.Second)
	scr.InjectKey(tcell.KeyRune, '4', tcell.ModAlt)
	waitFor(t, a, scr, " Editor ", 3*time.Second)
	if got := pane(); got != PaneCmd {
		t.Fatalf("Alt+4 from full screen: focus %s", got)
	}
}
