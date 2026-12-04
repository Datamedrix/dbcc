package ui

import (
	"errors"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"dbcc/internal/exec"
)

// A long server error wraps in the message log: its end is visible in a
// narrow log without horizontal scrolling.
func TestMessageLogWrapsLongErrors(t *testing.T) {
	l := NewMessageLog(NewTheme(256))
	err := errors.New("Error 1064 (42000): You have an error in your SQL syntax; check the manual that corresponds to your MySQL server version for the right syntax to use near 'FROMM customers' at line 1 END-OF-MESSAGE")
	l.Add(exec.Message{Stmt: "SELECT * FROMM customers", Err: err})
	scr := tcell.NewSimulationScreen("UTF-8")
	if e := scr.Init(); e != nil {
		t.Fatal(e)
	}
	scr.SetSize(60, 12)
	l.SetRect(0, 0, 60, 12)
	l.Draw(scr)
	scr.Show()
	text := strings.Join(screenText(scr), "\n")
	if !strings.Contains(text, "END-OF-MESSAGE") {
		t.Fatalf("end of the error not visible:\n%s", text)
	}
}
