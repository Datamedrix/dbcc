package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

// F10 always asks before quitting (owner request 2026-12-04); No/Esc stays.
func TestQuitAsks(t *testing.T) {
	a, scr, stop := startApp(t, emptyConfig(), Options{NoSplash: true})
	defer stop()
	waitFor(t, a, scr, "6RunAll", 2*time.Second)
	scr.InjectKey(tcell.KeyF10, 0, tcell.ModNone)
	waitFor(t, a, scr, "Quit dbcc?", 2*time.Second)
	scr.InjectKey(tcell.KeyEscape, 0, tcell.ModNone)
	time.Sleep(100 * time.Millisecond)
	if s := strings.Join(screenNow(a, scr), "\n"); strings.Contains(s, "Quit dbcc?") || !strings.Contains(s, "6RunAll") {
		t.Fatal("Esc did not cancel quitting")
	}
}
