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
//
// Locks: p.mu guards the pane's fields and is never held while calling
// into the emulator. emuMu guards the emulator's screen: output and resizes
// take it exclusively, Draw takes it shared once per frame (a consistent
// snapshot; one lock per cell would wait for a write per cell under heavy
// output). The emulator's callbacks run under emuMu and take titleMu only.
// emuMu also orders closing the PTY against Setsize.
// Order: emuMu before titleMu; p.mu alone.
type Pane struct {
	*tview.Box

	// Redraw asks the UI to redraw (it may block until the UI ran it; it is
	// never called on the UI goroutine).
	Redraw func()
	// OnExit runs on the goroutine that saw the shell end, with its exit
	// error (nil for status 0); the UI queues its own work.
	OnExit func(err error)

	mu      sync.Mutex
	emuMu   sync.RWMutex
	emu     *cvt.Emulator
	ptmx    *os.File
	cmd     *exec.Cmd
	input   chan func()
	notify  chan struct{}
	done    chan struct{}
	shell   string // base name of the shell, for the title
	w, h    int    // emulator size
	running bool

	titleMu sync.Mutex
	title   string // window title set by the shell (OSC 0/2)
}

// exitGrace is how long output of an ended shell is still read before the
// pane closes (a background job may keep the terminal open forever).
const exitGrace = 300 * time.Millisecond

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
	shell := p.shell
	p.mu.Unlock()
	p.titleMu.Lock()
	title := p.title
	p.titleMu.Unlock()
	if title != "" && title != shell {
		return shell + " — " + title
	}
	return shell
}

// Start runs shell in dir with a w×h terminal (TERM=xterm-256color).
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
	emu := cvt.NewEmulator(w, h)
	emu.SetCallbacks(cvt.Callbacks{
		Title: func(t string) { // under emuMu: titleMu only
			p.titleMu.Lock()
			p.title = strings.TrimSpace(t)
			p.titleMu.Unlock()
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
	p.shell, p.running = filepath.Base(shell), true
	p.titleMu.Lock()
	p.title = ""
	p.titleMu.Unlock()
	p.input = make(chan func(), 4096)
	p.notify = make(chan struct{}, 1)
	p.done = make(chan struct{})

	q := newQueue()
	go drainEmulator(emu, q) // emulator input (keys, paste, replies) → queue, never blocks
	go writePTY(ptmx, q)     // queue → shell, may block on a shell that does not read
	readDone := make(chan struct{})
	go p.readLoop(emu, ptmx, p.notify, readDone)
	go p.sendLoop(p.input, p.done)
	go p.redrawLoop(p.notify, p.done)
	go p.waitLoop(emu, ptmx, cmd, readDone, p.done)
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

// queue carries the emulator's input to the PTY. The emulator writes its
// replies to queries during Write (under emuMu) into an unbuffered pipe;
// the pipe is read at once into this queue, so a shell that does not read
// its input never holds emuMu (and with it the UI's Draw).
type queue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	closed bool
}

// queueLimit bounds the pending input; more is dropped (a paste into a
// program that does not read).
const queueLimit = 4 << 20

func newQueue() *queue {
	q := &queue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *queue) push(b []byte) {
	q.mu.Lock()
	if !q.closed && len(q.buf)+len(b) <= queueLimit {
		q.buf = append(q.buf, b...)
		q.cond.Signal()
	}
	q.mu.Unlock()
}

func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

// pop waits for data; ok is false once the queue is closed and empty.
func (q *queue) pop() (data []byte, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.buf) == 0 && !q.closed {
		q.cond.Wait()
	}
	if len(q.buf) == 0 {
		return nil, false
	}
	data, q.buf = q.buf, nil
	return data, true
}

func drainEmulator(emu *cvt.Emulator, q *queue) {
	buf := make([]byte, 4096)
	for {
		n, err := emu.Read(buf)
		if n > 0 {
			q.push(buf[:n])
		}
		if err != nil {
			q.close()
			return
		}
	}
}

func writePTY(ptmx *os.File, q *queue) {
	for {
		data, ok := q.pop()
		if !ok {
			return
		}
		if _, err := ptmx.Write(data); err != nil {
			for { // the terminal is gone: discard until the queue closes
				if _, ok := q.pop(); !ok {
					return
				}
			}
		}
	}
}

// readLoop copies the shell's output into the emulator until the terminal
// is closed (EIO when the shell and every child closed it).
func (p *Pane) readLoop(emu *cvt.Emulator, ptmx *os.File, notify, readDone chan struct{}) {
	defer close(readDone)
	buf := make([]byte, 32<<10)
	for {
		n, err := ptmx.Read(buf)
		if n > 0 {
			p.emuMu.Lock()
			_, _ = emu.Write(buf[:n])
			p.emuMu.Unlock()
			select {
			case notify <- struct{}{}:
			default:
			}
		}
		if err != nil {
			return
		}
	}
}

// waitLoop ends the pane when the shell process ends — not when the
// terminal reaches EOF, which a background job holding it may delay for
// ever. The remaining output is read for a short grace period.
func (p *Pane) waitLoop(emu *cvt.Emulator, ptmx *os.File, cmd *exec.Cmd, readDone, done chan struct{}) {
	werr := cmd.Wait()
	select {
	case <-readDone:
	case <-time.After(exitGrace):
	}
	// A background job that ignores SIGHUP can keep the terminal open: then
	// readLoop stays blocked in Read and the descriptor is really closed
	// only when the job writes or ends (creack/pty leaves it in blocking
	// mode, so Close does not interrupt the Read). Bounded and invisible;
	// accepted (architect review 2026-12-04).
	emu.Close()    // ends drainEmulator, the queue and writePTY
	p.emuMu.Lock() // not during resize's Setsize, which uses the descriptor
	ptmx.Close()
	p.emuMu.Unlock()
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

// resize follows the pane's inner size. The emulator is resized outside
// p.mu (see the lock order on Pane).
func (p *Pane) resize(w, h int) {
	if w < 1 || h < 1 {
		return
	}
	p.mu.Lock()
	if !p.running || (w == p.w && h == p.h) {
		p.mu.Unlock()
		return
	}
	p.w, p.h = w, h
	emu, ptmx := p.emu, p.ptmx
	p.mu.Unlock()
	p.emuMu.Lock() // also keeps waitLoop from closing ptmx during Setsize
	emu.Resize(w, h)
	_ = pty.Setsize(ptmx, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
	p.emuMu.Unlock()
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
	p.emuMu.RLock()
	defer p.emuMu.RUnlock()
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
			p.send(func() {
				p.emuMu.RLock() // the key's bytes depend on the modes set by the program
				defer p.emuMu.RUnlock()
				emu.SendKey(k)
			})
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
			p.send(func() {
				p.emuMu.RLock() // bracketed or not, as the program asked
				defer p.emuMu.RUnlock()
				emu.Paste(text)
			})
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
