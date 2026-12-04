package term

import (
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/gdamore/tcell/v2"
)

func TestKey(t *testing.T) {
	cases := []struct {
		ev   *tcell.EventKey
		want uv.KeyPressEvent
	}{
		{tcell.NewEventKey(tcell.KeyRune, 'a', tcell.ModNone), uv.KeyPressEvent{Code: 'a', Text: "a"}},
		{tcell.NewEventKey(tcell.KeyRune, 'A', tcell.ModShift), uv.KeyPressEvent{Code: 'A', Text: "A"}},
		{tcell.NewEventKey(tcell.KeyRune, 'x', tcell.ModAlt), uv.KeyPressEvent{Code: 'x', Mod: uv.ModAlt}},
		{tcell.NewEventKey(tcell.KeyCtrlC, 0, tcell.ModCtrl), uv.KeyPressEvent{Code: 'c', Mod: uv.ModCtrl}},
		{tcell.NewEventKey(tcell.KeyEnter, 0, tcell.ModNone), uv.KeyPressEvent{Code: uv.KeyEnter}},
		{tcell.NewEventKey(tcell.KeyTab, 0, tcell.ModNone), uv.KeyPressEvent{Code: uv.KeyTab}},
		{tcell.NewEventKey(tcell.KeyBacktab, 0, tcell.ModShift), uv.KeyPressEvent{Code: uv.KeyTab, Mod: uv.ModShift}},
		{tcell.NewEventKey(tcell.KeyBackspace2, 0, tcell.ModNone), uv.KeyPressEvent{Code: uv.KeyBackspace}},
		{tcell.NewEventKey(tcell.KeyUp, 0, tcell.ModCtrl), uv.KeyPressEvent{Code: uv.KeyUp, Mod: uv.ModCtrl}},
		{tcell.NewEventKey(tcell.KeyF5, 0, tcell.ModNone), uv.KeyPressEvent{Code: uv.KeyF5}},
		{tcell.NewEventKey(tcell.KeyRune, ' ', tcell.ModNone), uv.KeyPressEvent{Code: uv.KeySpace, Text: " "}},
	}
	for _, c := range cases {
		got, ok := Key(c.ev)
		if !ok || got != c.want {
			t.Errorf("%v: got %+v (%v), want %+v", c.ev.Name(), got, ok, c.want)
		}
	}
	if s := rawKey(tcell.NewEventKey(tcell.KeyCtrlBackslash, 0, tcell.ModCtrl)); s != "\x1c" {
		t.Errorf("Ctrl+\\: %q", s)
	}
}

func TestEnvironSetsTerm(t *testing.T) {
	t.Setenv("TERM", "screen")
	t.Setenv("COLUMNS", "99")
	var term, cols int
	for _, kv := range environ() {
		switch kv {
		case "TERM=xterm-256color":
			term++
		case "COLUMNS=99", "TERM=screen":
			cols++
		}
	}
	if term != 1 || cols != 0 {
		t.Fatalf("TERM=xterm-256color %d times, outer values %d times", term, cols)
	}
}
