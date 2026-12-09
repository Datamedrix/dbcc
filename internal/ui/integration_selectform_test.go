//go:build integration

package ui

import (
	"context"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"dbcc/internal/exec"
	"dbcc/internal/meta"
	"dbcc/internal/ui/editor"
)

// F4 on the free result of a simple single-table SELECT run in an editor
// tab opens the row form on the table (A33), resolved in the database the
// statement ran in and written through the tab's session; a JOIN query is
// refused with the explaining message.
func TestSimpleSelectOpensForm(t *testing.T) {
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
				return r.RunScript(context.Background(), "USE dbccui;\nSELECT i.label, i.id FROM items i WHERE i.id >= 2 ORDER BY id", 0)
			})
			waitFor(t, a, scr, "second", 5*time.Second)
			// The path moves elsewhere: the statement's database still counts.
			a.invoke("cd", "/it/mysql")
			waitFor(t, a, scr, "/it/mysql >", 5*time.Second)
			type state struct {
				origin bool
				sess   bool
			}
			ch := make(chan state, 1)
			a.tv.QueueUpdateDraw(func() {
				res := a.results.CurrentResult()
				s, _ := a.formSession(meta.Path{Conn: "it", Database: "dbccui", Object: "items"}, res)
				ch <- state{res.Origin != nil, s != nil && s == a.tabSessionOf(tab)}
				a.tv.SetFocus(a.results.Current().primitive())
				a.gridAction("edit_row")
			})
			if st := <-ch; st.origin || !st.sess {
				t.Fatalf("result has an origin %v; form on the tab's session %v", st.origin, st.sess)
			}
			waitFor(t, a, scr, " Edit dbccui.items (id=2) ", 5*time.Second)
			scr.InjectKey(tcell.KeyEscape, 0, tcell.ModNone)
			time.Sleep(200 * time.Millisecond)

			// A join is not simple: F7 explains why.
			a.runSQL(tab, func(r *exec.Runner) error {
				return r.RunScript(context.Background(), "SELECT i.id, i.label FROM items i JOIN items j ON j.id = i.id", 0)
			})
			waitFor(t, a, scr, "first", 5*time.Second)
			msg := make(chan string, 1)
			a.tv.QueueUpdateDraw(func() {
				a.tv.SetFocus(a.results.Current().primitive())
				a.gridAction("new_row")
				msg <- a.lastErr
			})
			if m := <-msg; m != errFormSource {
				t.Fatalf("join: lastErr %q", m)
			}
			if name, _ := a.pages.GetFrontPage(); name == "form" {
				t.Fatal("a form opened on a join")
			}

			// A simple query on a missing table name cannot run; one on a
			// table that was dropped since says so.
			a.runSQL(tab, func(r *exec.Runner) error {
				return r.RunScript(context.Background(), "CREATE TABLE gone (id INT PRIMARY KEY);\nINSERT INTO gone VALUES (1);\nSELECT * FROM gone", 0)
			})
			time.Sleep(500 * time.Millisecond)
			a.runSQL(tab, func(r *exec.Runner) error {
				_, err := r.Exec(context.Background(), "DROP TABLE gone")
				return err
			})
			time.Sleep(300 * time.Millisecond)
			a.tv.QueueUpdateDraw(func() {
				a.tv.SetFocus(a.results.Current().primitive())
				a.gridAction("new_row")
			})
			deadline := time.Now().Add(5 * time.Second)
			for {
				got := make(chan string, 1)
				a.tv.QueueUpdate(func() { got <- a.lastErr })
				m := <-got
				if m == "no such table: gone" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("dropped table: lastErr %q", m)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}
