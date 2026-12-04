//go:build integration

package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"dbcc/internal/exec"
	"dbcc/internal/ui/editor"
)

// TestTabsHaveOwnSessions (A32): USE and session variables of one editor
// tab do not reach another; a later run in the first tab still sees its own.
func TestTabsHaveOwnSessions(t *testing.T) {
	for server, addr := range itServers(t) {
		t.Run(server, func(t *testing.T) {
			cfg := itProfile(t, "it", addr, nil)
			seed(t, cfg, "it")
			a, scr, stop := startApp(t, cfg, Options{NoSplash: true, Profile: "it"})
			defer stop()
			waitFor(t, a, scr, "information_schema", 5*time.Second)
			var t1, t2 *editor.Tab
			done := make(chan struct{})
			a.tv.QueueUpdateDraw(func() {
				t1 = a.editors.Current()
				t2 = a.newScratch()
				close(done)
			})
			<-done
			run := func(tab *editor.Tab, sql string) {
				a.runSQL(tab, func(r *exec.Runner) error { return r.RunScript(context.Background(), sql, 0) })
			}
			probe := func(label string) string {
				// CAST: an unset @x has no type, CONCAT would return binary.
				return "SELECT CAST(CONCAT('" + label + ":', IFNULL(DATABASE(),'none'), ':', IFNULL(@x,'unset')) AS CHAR) AS probe"
			}
			run(t1, "USE dbccui;\nSET @x = 41;\n"+probe("T1a"))
			waitFor(t, a, scr, "T1a:dbccui:41", 5*time.Second)
			run(t2, probe("T2"))
			waitFor(t, a, scr, "T2:none:unset", 5*time.Second)
			run(t1, probe("T1b"))
			waitFor(t, a, scr, "T1b:dbccui:41", 5*time.Second)
			if a.tabSessionOf(t1) == a.tabSessionOf(t2) || a.tabSessionOf(t1).Database() != "dbccui" {
				t.Fatal("tabs share a session or the USE was not recorded")
			}
			// Closing the tab closes its session.
			s1 := a.tabSessionOf(t1)
			a.tv.QueueUpdateDraw(func() { a.releaseTabSession(t1) })
			select {
			case <-s1.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("tab session not closed")
			}
		})
	}
}

// F5 on a result of an editor tab re-runs it on the tab's session, not on
// the current path's (architect review A32, finding 1).
func TestTabResultRerunsOnTabSession(t *testing.T) {
	for server, addr := range itServers(t) {
		t.Run(server, func(t *testing.T) {
			cfg := itProfile(t, "it", addr, nil)
			seed(t, cfg, "it")
			a, scr, stop := startApp(t, cfg, Options{NoSplash: true, Profile: "it"})
			defer stop()
			waitFor(t, a, scr, "information_schema", 5*time.Second)
			var tab *editor.Tab
			done := make(chan struct{})
			a.tv.QueueUpdateDraw(func() { tab = a.editors.Current(); close(done) })
			<-done
			a.runSQL(tab, func(r *exec.Runner) error {
				return r.RunScript(context.Background(), "USE dbccui;\nSELECT CAST(CONCAT('rows:', COUNT(*)) AS CHAR) AS n FROM items", 0)
			})
			waitFor(t, a, scr, "rows:2", 5*time.Second)
			// Move the path to another database: the result still belongs to the tab.
			a.invoke("cd", "/it/mysql")
			waitFor(t, a, scr, "/it/mysql >", 5*time.Second)
			got := make(chan bool, 1)
			a.tv.QueueUpdateDraw(func() {
				res := a.results.CurrentResult()
				got <- res != nil && a.sessionOf(res) == a.tabSessionOf(tab)
			})
			if !<-got {
				t.Fatal("the result is not tied to the tab's session")
			}
			a.tv.QueueUpdateDraw(func() {
				a.tv.SetFocus(a.results.Current().primitive())
				a.gridAction("rerun")
			})
			time.Sleep(500 * time.Millisecond)
			lines := waitFor(t, a, scr, "rows:2", 5*time.Second)
			if strings.Contains(strings.Join(lines, "\n"), "doesn't exist") {
				t.Fatal("rerun ran in the path's database")
			}
		})
	}
}

// A run queued before its tab closes opens no session (finding 3a).
func TestQueuedRunOfClosedTabOpensNoSession(t *testing.T) {
	for server, addr := range itServers(t) {
		t.Run(server, func(t *testing.T) {
			cfg := itProfile(t, "it", addr, nil)
			a, scr, stop := startApp(t, cfg, Options{NoSplash: true, Profile: "it"})
			defer stop()
			waitFor(t, a, scr, "information_schema", 5*time.Second)
			var tab *editor.Tab
			done := make(chan struct{})
			a.tv.QueueUpdateDraw(func() { tab = a.newScratch(); close(done) })
			<-done
			a.do(func() { time.Sleep(300 * time.Millisecond) }) // keep the worker busy
			a.runSQL(tab, func(r *exec.Runner) error { return r.RunScript(context.Background(), "SELECT 1", 0) })
			a.tv.QueueUpdateDraw(func() { a.releaseTabSession(tab) })
			idle := make(chan struct{})
			a.do(func() { close(idle) })
			<-idle
			if s := a.tabSessionOf(tab); s != nil {
				t.Fatal("a closed tab got a session")
			}
		})
	}
}
