package ui

import (
	"fmt"
	"os"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"dbcc/internal/exec"
	"dbcc/internal/ui/term"
)

// Terminal pane (A31): the owner's shell below the tree and the editor and
// results, over the full width. Alt+T shows and focuses it, hides it when
// it has the focus (the shell keeps running); Alt+Up/Alt+Down change its
// height; F11/Alt+M with the terminal focused gives it the whole screen
// inside a frame titled "dbcc ▸ Terminal", the status line stays.

const (
	termDefaultHeight = 12 // rows including the frame
	termMinHeight     = 4
	termStep          = 2
)

// termKeys are the only actions dbcc keeps while the terminal has the
// focus; every other key goes to the shell.
var termKeys = map[string]bool{
	"terminal": true, "term_grow": true, "term_shrink": true,
	"maximize": true, "maximize_alt": true,
	"focus_tree": true, "focus_editor": true, "focus_results": true,
}

// termPaneKeys lead from the terminal to the other panes: Alt+1 tree,
// Alt+2 editor, Alt+3 results, Alt+4 command line. Alt+F1–F3 do the same
// but are taken by many desktops; elsewhere Alt+digit stays the F-key
// fallback.
var termPaneKeys = map[rune]string{
	'1': "focus_tree", '2': "focus_editor", '3': "focus_results", '4': "cmdline",
}

// termPane returns the terminal primitive, creating it on first use.
func (a *App) termPane() *term.Pane {
	if a.term != nil {
		return a.term
	}
	p := term.New()
	p.SetBorder(true).SetTitleAlign(tview.AlignRight)
	p.Redraw = func() { a.tv.QueueUpdateDraw(func() {}) }
	p.OnExit = func(err error) {
		a.tv.QueueUpdateDraw(func() { a.termExited(err) })
	}
	a.term = p
	if a.termHeight == 0 {
		a.termHeight = termDefaultHeight
	}
	return p
}

// toggleTerminal implements Alt+T: show and focus the terminal (starting a
// shell if none runs), focus it when it is shown but not focused, hide it
// when it has the focus.
func (a *App) toggleTerminal() {
	p := a.termPane()
	switch {
	case a.termShown && p.HasFocus():
		a.hideTerminal()
	case a.termShown:
		a.termPrev = a.tv.GetFocus()
		a.tv.SetFocus(p)
	default:
		if !p.Running() {
			dir, _ := os.Getwd()
			_, _, w, _ := a.pages.GetRect()
			if err := p.Start(term.Shell(), dir, max(w-2, 20), max(a.termHeight-2, 2)); err != nil {
				a.log.Add(exec.Message{Err: fmt.Errorf("terminal: %w", err)})
				a.lastErr = oneLine(err.Error())
				return
			}
		}
		a.termShown = true
		a.termPrev = a.tv.GetFocus()
		a.layoutMain()
		a.tv.SetFocus(p)
	}
}

// hideTerminal removes the pane from the layout; the shell keeps running.
func (a *App) hideTerminal() {
	a.termShown, a.termMax = false, false
	a.layoutMain()
	a.focusAfterTerminal()
}

func (a *App) focusAfterTerminal() {
	prev := a.termPrev
	a.termPrev = nil
	if prev == nil || prev == tview.Primitive(a.term) {
		a.focusDefault()
		return
	}
	a.tv.SetFocus(prev)
}

// termExited runs on the UI goroutine when the shell ended: the pane
// closes; the next Alt+T starts a new shell.
func (a *App) termExited(err error) {
	msg := "terminal: shell exited"
	if err != nil {
		msg += " (" + err.Error() + ")"
	}
	a.log.Add(exec.Message{Info: msg, Affected: -1, Returned: -1})
	if a.term.Running() {
		return // a new shell was started meanwhile (Alt+T): keep its pane
	}
	if a.termShown {
		focused := a.term.HasFocus()
		a.termShown, a.termMax = false, false
		a.layoutMain()
		if focused {
			a.focusAfterTerminal()
		}
	}
}

// resizeTerminal changes the height by delta rows (Alt+Up/Alt+Down); it
// reports false when the terminal is not shown, so the key passes on.
func (a *App) resizeTerminal(delta int) bool {
	if !a.termShown {
		return false
	}
	if a.termMax {
		return true
	}
	_, _, _, h := a.pages.GetRect()
	limit := h - 3 - 6 // command line, status and footer; at least 6 rows above
	n := min(max(a.termHeight+delta, termMinHeight), max(limit, termMinHeight))
	if n != a.termHeight {
		a.termHeight = n
		a.layoutMain()
	}
	return true
}

// toggleTermMax gives the terminal the whole screen above the status line
// (F11/Alt+M with the terminal focused), and back.
func (a *App) toggleTermMax() {
	a.termMax = !a.termMax
	a.layoutMain()
}

// layoutMain builds the main column: body, terminal, command line, status
// line, footer; in terminal full screen only the terminal, status and
// footer.
func (a *App) layoutMain() {
	m := a.mainFlex
	m.Clear()
	if a.termShown && a.termMax {
		m.AddItem(a.term, 0, 1, true)
	} else {
		m.AddItem(a.body, 0, 1, false)
		if a.termShown {
			m.AddItem(a.term, a.termHeight, 0, false)
		}
		m.AddItem(a.cmd, 1, 0, false)
	}
	m.AddItem(a.status, 1, 0, false).AddItem(a.footer, 1, 0, false)
	a.termTitle()
}

// termTitle sets the frame title; in full screen it says where one is.
func (a *App) termTitle() {
	if a.term == nil {
		return
	}
	name := a.term.Title()
	if a.termMax {
		a.term.SetTitle(" dbcc ▸ Terminal (" + tview.Escape(name) + ") — Alt+M / F11: back · Alt+T: hide ")
		a.term.SetTitleAlign(tview.AlignCenter)
		return
	}
	a.term.SetTitle(" Terminal (" + tview.Escape(name) + ") ")
	a.term.SetTitleAlign(tview.AlignRight)
}

// termKey filters the keys while the terminal has the focus: dbcc's few
// keys are handled, all others go to the shell. A Ctrl+C is passed on as a
// copy so that tview does not stop the application.
func (a *App) termKey(ev *tcell.EventKey) *tcell.EventKey {
	if action, ok := termPaneKeys[ev.Rune()]; ok && ev.Key() == tcell.KeyRune && ev.Modifiers() == tcell.ModAlt {
		if action == "cmdline" {
			a.leaveTermMax()
		}
		a.handle(PaneTerm, action)
		return nil
	}
	if action := a.keymap.Action(PaneTerm, ev); termKeys[action] {
		if a.handle(PaneTerm, action) {
			return nil
		}
	}
	if ev.Key() == tcell.KeyCtrlC {
		return tcell.NewEventKey(ev.Key(), ev.Rune(), ev.Modifiers())
	}
	return ev
}
