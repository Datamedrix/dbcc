package ui

import (
	"strings"
	"testing"
)

// The terminal keys are listed under "Global keys" in the help of every pane.
func TestHelpListsTerminalKeys(t *testing.T) {
	a, _, stop := startApp(t, emptyConfig(), Options{NoSplash: true})
	defer stop()
	for _, pane := range []string{PaneTree, PaneEditor, PaneGrid, PaneForm, PaneCmd, PaneTerm, PaneGlobal} {
		ch := make(chan string, 1)
		a.tv.QueueUpdate(func() { ch <- renderHelp(a.helpEntries(pane), "", 100) })
		text := <-ch
		g := strings.Index(text, "Global keys")
		if g < 0 {
			t.Fatalf("%s: no Global keys section", pane)
		}
		for _, k := range []string{"Alt+T", "Alt+Up", "Alt+Down"} {
			if !strings.Contains(text[g:], k) {
				t.Errorf("%s: %s missing under Global keys", pane, k)
			}
		}
	}
}
