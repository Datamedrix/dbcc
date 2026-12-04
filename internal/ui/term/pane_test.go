package term

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

// script writes an executable shell script and returns its path; it is
// started as the pane's "shell".
func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func startPane(t *testing.T, shell string) (*Pane, tcell.SimulationScreen) {
	t.Helper()
	p := New()
	scr := tcell.NewSimulationScreen("")
	if err := scr.Init(); err != nil {
		t.Fatal(err)
	}
	scr.SetSize(200, 100)
	if err := p.Start(shell, t.TempDir(), 80, 24); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p, scr
}

// drawLoop resizes and draws the pane n times; it fails when that blocks.
func drawLoop(t *testing.T, p *Pane, scr tcell.Screen, n int, limit time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		for i := 0; i < n; i++ {
			p.SetRect(0, 0, 40+i%30, 10+i%7)
			p.Draw(scr)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatal("Draw blocked")
	}
}

// A shell that sets its title all the time while the pane is resized:
// the title callback runs under the emulator's lock and must not wait for
// the pane's lock that Draw holds (lock-order inversion, architect review).
func TestTitleWhileResizing(t *testing.T) {
	p, scr := startPane(t, script(t, `while :; do printf '\033]0;t\007'; done`))
	drawLoop(t, p, scr, 1500, 20*time.Second)
	if !strings.Contains(p.Title(), "t") {
		t.Fatalf("title %q", p.Title())
	}
}

// A program that does not read its input while a large paste is pending
// asks for the cursor position: the emulator's reply must not block the
// emulator (and with it Draw) until the program reads.
func TestQueryWhileInputIsBlocked(t *testing.T) {
	p, scr := startPane(t, script(t, `sleep 1; printf '\033[6n'; sleep 3`))
	paste := strings.Repeat("x", 256<<10)
	p.send(func() { p.emu.SendText(paste) })
	time.Sleep(1500 * time.Millisecond) // the query has been answered (or is stuck)
	drawLoop(t, p, scr, 200, 3*time.Second)
}

// The pane ends with the shell even if a background job keeps the
// terminal open.
func TestExitWithBackgroundJob(t *testing.T) {
	exited := make(chan error, 1)
	p := New()
	p.OnExit = func(err error) { exited <- err }
	// The job ignores the SIGHUP the kernel sends when the shell (session
	// leader) ends, so it keeps the terminal open.
	sh := script(t, `trap '' HUP; sleep 2 & echo started`)
	if err := p.Start(sh, t.TempDir(), 80, 24); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	start := time.Now()
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("pane still running after the shell ended")
	}
	if d := time.Since(start); d < exitGrace/2 {
		t.Fatalf("ended after %v: the background job did not keep the terminal open", d)
	}
	if p.Running() {
		t.Fatal("Running after exit")
	}
	// A new shell can be started in the same pane.
	if err := p.Start(script(t, `exit 0`), t.TempDir(), 80, 24); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("second shell did not end")
	}
}
