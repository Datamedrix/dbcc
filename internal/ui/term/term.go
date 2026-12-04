// Package term is the terminal pane of the UI (A31): the owner's shell in
// a pseudo-terminal, emulated by charm.land/cvt and drawn cell by cell as a
// tview primitive.
//
// Goroutines: a reader copies the PTY output into the emulator; a drain
// copies the emulator's input (keys, paste, query replies) to the PTY — it
// must always run, the emulator's input pipe is unbuffered; an input
// goroutine sends keys to the emulator so that a shell that does not read
// never blocks the UI goroutine; a notifier asks the UI to redraw, at most
// once per frame.
package term

import (
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// frame is the shortest interval between two redraws caused by output.
const frame = 16 * time.Millisecond

// Pane is the terminal primitive. The zero value is not usable; use New.
type Pane struct {
	*tview.Box

	// Redraw asks the UI to redraw (it may block until the UI ran it; it is
	// never called on the UI goroutine).
	Redraw func()
	// OnExit runs on the goroutine that saw the shell end, with its exit
	// error (nil for status 0); the UI queues its own work.
	OnExit func(err error)

	mu      sync.Mutex
	emu     *cvt.SafeEmulator
	ptmx    *os.File
	cmd     *exec.Cmd
	input   chan func()
	notify  chan struct{}
	done    chan struct{}
	shell   string // base name of the shell, for the title
	title   string // window title set by the shell (OSC 0/2)
	w, h    int    // emulator size
	running bool
}

// New returns a pane without a shell; Start runs one.
func New() *Pane {
	return &Pane{Box: tview.NewBox()}
}

// Shell returns the shell to run: $SHELL, else /bin/sh.
func Shell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	return "/bin/sh"
}

// Running reports whether a shell runs in the pane.
func (p *Pane) Running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running
}

// Title is the pane's label: the shell's name and the title it set.
func (p *Pane) Title() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.title != "" && p.title != p.shell {
		return p.shell + " — " + p.title
	}
	return p.shell
}

// Start runs shell in dir with a w×h terminal. env is added to the
// process environment (TERM is set to xterm-256color).
func (p *Pane) Start(shell, dir string, w, h int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		return errors.New("the terminal already runs a shell")
	}
	if w < 1 {
		w = 80
	}
	if h < 1 {
		h = 24
	}
	emu := cvt.NewSafeEmulator(w, h)
	emu.SetCallbacks(cvt.Callbacks{
		Title: func(t string) {
			p.mu.Lock()
			p.title = strings.TrimSpace(t)
			p.mu.Unlock()
		},
	})
	cmd := exec.Command(shell)
	cmd.Dir = dir
	cmd.Env = environ()
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
	if err != nil {
		emu.Close()
		return fmt.Errorf("start %s: %w", shell, err)
	}
	p.emu, p.ptmx, p.cmd, p.w, p.h = emu, ptmx, cmd, w, h
	p.shell, p.title, p.running = filepath.Base(shell), "", true
	p.input = make(chan func(), 4096)
	p.notify = make(chan struct{}, 1)
	p.done = make(chan struct{})

	go func() { _, _ = io.Copy(ptmx, emu) }() // drain: keys and replies to the shell
	go p.sendLoop(p.input, p.done)
	go p.redrawLoop(p.notify, p.done)
	go p.readLoop(emu, ptmx, cmd, p.notify, p.done)
	return nil
}

// environ is the shell's environment: the process environment with
// TERM=xterm-256color (what the emulator implements) and without the size
// variables of the outer terminal.
func environ() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "TERM", "LINES", "COLUMNS", "TERM_PROGRAM", "TERM_PROGRAM_VERSION":
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TERM=xterm-256color")
}

func (p *Pane) readLoop(emu *cvt.SafeEmulator, ptmx *os.File, cmd *exec.Cmd, notify chan struct{}, done chan struct{}) {
	buf := make([]byte, 32<<10)
	for {
		n, err := ptmx.Read(buf)
		if n > 0 {
			_, _ = emu.Write(buf[:n])
			select {
			case notify <- struct{}{}:
			default:
			}
		}
		if err != nil {
			break // EIO when the shell and its children closed the terminal
		}
	}
	werr := cmd.Wait()
	emu.Close()
	ptmx.Close()
	p.mu.Lock()
	p.running = false
	p.mu.Unlock()
	close(done)
	if p.Redraw != nil {
		p.Redraw()
	}
	if p.OnExit != nil {
		p.OnExit(werr)
	}
}

func (p *Pane) redrawLoop(notify, done chan struct{}) {
	for {
		select {
		case <-done:
			return
		case <-notify:
			if p.Redraw != nil {
				p.Redraw()
			}
			time.Sleep(frame)
		}
	}
}

func (p *Pane) sendLoop(input chan func(), done chan struct{}) {
	for {
		select {
		case <-done:
			return
		case f := <-input:
			f()
		}
	}
}

// send queues input for the shell; it never blocks the caller (input is
// dropped when 4096 events are pending).
func (p *Pane) send(f func()) {
	p.mu.Lock()
	in, running := p.input, p.running
	p.mu.Unlock()
	if !running {
		return
	}
	select {
	case in <- f:
	default:
	}
}

// Close ends the shell: SIGHUP to its process group, as a terminal emulator
// does when its window closes.
func (p *Pane) Close() {
	p.mu.Lock()
	cmd, running := p.cmd, p.running
	p.mu.Unlock()
	if running && cmd != nil && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
	}
}

// resize follows the pane's inner size.
func (p *Pane) resize(w, h int) {
	if w < 1 || h < 1 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.running || (w == p.w && h == p.h) {
		return
	}
	p.w, p.h = w, h
	p.emu.Resize(w, h)
	_ = pty.Setsize(p.ptmx, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
}

// Draw implements tview.Primitive.
func (p *Pane) Draw(screen tcell.Screen) {
	p.Box.DrawForSubclass(screen, p)
	x, y, w, h := p.GetInnerRect()
	p.resize(w, h)
	p.mu.Lock()
	emu, running := p.emu, p.running
	p.mu.Unlock()
	if emu == nil {
		return
	}
	for row := 0; row < h; row++ {
		for col := 0; col < w; col++ {
			c := emu.CellAt(col, row)
			if c == nil {
				screen.SetContent(x+col, y+row, ' ', nil, tcell.StyleDefault)
				continue
			}
			if c.Width == 0 {
				continue // second half of a wide character
			}
			rs := []rune(c.Content)
			if len(rs) == 0 {
				rs = []rune{' '}
			}
			screen.SetContent(x+col, y+row, rs[0], rs[1:], style(c.Style))
		}
	}
	if running && p.HasFocus() && !emu.CursorHidden() {
		cp := emu.CursorPosition()
		if cp.X >= 0 && cp.X < w && cp.Y >= 0 && cp.Y < h {
			screen.ShowCursor(x+cp.X, y+cp.Y)
		}
	}
}

// style converts a cell style.
func style(s uv.Style) tcell.Style {
	st := tcell.StyleDefault.Foreground(colorOf(s.Fg)).Background(colorOf(s.Bg))
	a := s.Attrs
	st = st.Bold(a&uv.AttrBold != 0).Dim(a&uv.AttrFaint != 0).Italic(a&uv.AttrItalic != 0).
		Blink(a&(uv.AttrBlink|uv.AttrRapidBlink) != 0).Reverse(a&uv.AttrReverse != 0).
		StrikeThrough(a&uv.AttrStrikethrough != 0).Underline(s.Underline != 0)
	if a&uv.AttrConceal != 0 {
		st = st.Foreground(colorOf(s.Bg))
	}
	return st
}

// colorOf converts an emulator colour; nil is the terminal's default.
func colorOf(c color.Color) tcell.Color {
	switch v := c.(type) {
	case nil:
		return tcell.ColorDefault
	case ansi.BasicColor:
		return tcell.PaletteColor(int(v))
	case ansi.IndexedColor:
		return tcell.PaletteColor(int(v))
	default:
		r, g, b, _ := v.RGBA()
		return tcell.NewRGBColor(int32(r>>8), int32(g>>8), int32(b>>8))
	}
}

// InputHandler implements tview.Primitive: every key goes to the shell
// (the application keeps its few keys in its input capture).
func (p *Pane) InputHandler() func(event *tcell.EventKey, setFocus func(p tview.Primitive)) {
	return p.WrapInputHandler(func(ev *tcell.EventKey, _ func(tview.Primitive)) {
		p.mu.Lock()
		emu := p.emu
		p.mu.Unlock()
		if emu == nil {
			return
		}
		if k, ok := Key(ev); ok {
			p.send(func() { emu.SendKey(k) })
		} else if s := rawKey(ev); s != "" {
			p.send(func() { emu.SendText(s) })
		}
	})
}

// PasteHandler implements tview.Primitive: pasted text goes to the shell,
// bracketed when the program asked for it.
func (p *Pane) PasteHandler() func(text string, setFocus func(p tview.Primitive)) {
	return p.WrapPasteHandler(func(text string, _ func(tview.Primitive)) {
		p.mu.Lock()
		emu := p.emu
		p.mu.Unlock()
		if emu != nil {
			p.send(func() { emu.Paste(text) })
		}
	})
}

// specials maps tcell keys to emulator key codes.
var specials = map[tcell.Key]rune{
	tcell.KeyUp: uv.KeyUp, tcell.KeyDown: uv.KeyDown, tcell.KeyLeft: uv.KeyLeft, tcell.KeyRight: uv.KeyRight,
	tcell.KeyHome: uv.KeyHome, tcell.KeyEnd: uv.KeyEnd, tcell.KeyPgUp: uv.KeyPgUp, tcell.KeyPgDn: uv.KeyPgDown,
	tcell.KeyInsert: uv.KeyInsert, tcell.KeyDelete: uv.KeyDelete,
	tcell.KeyEnter: uv.KeyEnter, tcell.KeyTab: uv.KeyTab, tcell.KeyEscape: uv.KeyEscape,
	tcell.KeyBackspace: uv.KeyBackspace, tcell.KeyBackspace2: uv.KeyBackspace,
}

// Key converts a tcell key event to the emulator's key event; ok is false
// for keys it has no code for (see rawKey).
func Key(ev *tcell.EventKey) (uv.KeyPressEvent, bool) {
	var mod uv.KeyMod
	m := ev.Modifiers()
	if m&tcell.ModShift != 0 {
		mod |= uv.ModShift
	}
	if m&tcell.ModAlt != 0 {
		mod |= uv.ModAlt
	}
	if m&tcell.ModCtrl != 0 {
		mod |= uv.ModCtrl
	}
	if m&tcell.ModMeta != 0 {
		mod |= uv.ModMeta
	}
	k := ev.Key()
	switch {
	case k == tcell.KeyRune:
		r := ev.Rune()
		mod &^= uv.ModShift // the rune already is the shifted character
		if r == ' ' {
			return uv.KeyPressEvent{Code: uv.KeySpace, Text: textFor(" ", mod), Mod: mod}, true
		}
		if mod&uv.ModCtrl != 0 {
			return uv.KeyPressEvent{Code: toLower(r), Mod: mod}, true
		}
		return uv.KeyPressEvent{Code: r, Text: textFor(string(r), mod), Mod: mod}, true
	case k == tcell.KeyBacktab:
		return uv.KeyPressEvent{Code: uv.KeyTab, Mod: mod | uv.ModShift}, true
	case k >= tcell.KeyF1 && k <= tcell.KeyF12:
		return uv.KeyPressEvent{Code: uv.KeyF1 + rune(k-tcell.KeyF1), Mod: mod}, true
	}
	if c, ok := specials[k]; ok {
		if k == tcell.KeyEnter || k == tcell.KeyTab || k == tcell.KeyEscape {
			mod &^= uv.ModCtrl // tcell reports these control characters with Ctrl
		}
		// KeyBackspace is 0x08 (Ctrl+H): with Ctrl the emulator sends 0x08,
		// the Backspace key itself arrives as KeyBackspace2 (DEL).
		return uv.KeyPressEvent{Code: c, Mod: mod}, true
	}
	switch {
	case k == tcell.KeyNUL:
		return uv.KeyPressEvent{Code: uv.KeySpace, Mod: mod | uv.ModCtrl}, true
	case k >= tcell.KeyCtrlA && k <= tcell.KeyCtrlZ:
		return uv.KeyPressEvent{Code: 'a' + rune(k-tcell.KeyCtrlA), Mod: mod | uv.ModCtrl}, true
	}
	return uv.KeyPressEvent{}, false
}

// rawKey returns the bytes of the remaining control keys (Ctrl+\, Ctrl+],
// Ctrl+^, Ctrl+_), with ESC in front for Alt.
func rawKey(ev *tcell.EventKey) string {
	k := ev.Key()
	if k < tcell.KeyCtrlBackslash || k > tcell.KeyCtrlUnderscore {
		return ""
	}
	// tcell v2.13 codes these keys as the ASCII character ('\\' = 92);
	// the control character is its low five bits (0x1c).
	s := string(rune(k & 0x1f))
	if ev.Modifiers()&tcell.ModAlt != 0 {
		s = "\x1b" + s
	}
	return s
}

func textFor(s string, mod uv.KeyMod) string {
	if mod&(uv.ModAlt|uv.ModCtrl|uv.ModMeta) != 0 {
		return ""
	}
	return s
}

func toLower(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + 'a' - 'A'
	}
	return r
}
