//go:build integration

package form

import (
	"context"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"dbcc/internal/dialect/mysql"
	"dbcc/internal/exec"
	"dbcc/internal/meta"
)

// An UPDATE that MySQL/MariaDB report as 0 changed rows: the form reads the
// record back and names the cause (no record / already equal / trigger).
func TestIntegrationZeroRowUpdate(t *testing.T) {
	for _, s := range itServers(t) {
		t.Run(s.name, func(t *testing.T) {
			admin := openDB(t, s, "")
			for _, q := range []string{"DROP DATABASE IF EXISTS " + itDB, "CREATE DATABASE " + itDB} {
				if _, err := admin.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { admin.Exec("DROP DATABASE IF EXISTS " + itDB) })
			db := openDB(t, s, itDB)
			for _, q := range []string{
				"CREATE TABLE users (id INT NOT NULL PRIMARY KEY, username VARCHAR(60) NOT NULL)",
				"CREATE TABLE guarded (id INT NOT NULL PRIMARY KEY, username VARCHAR(60) NOT NULL)",
				"CREATE TRIGGER trg_keep_username BEFORE UPDATE ON guarded FOR EACH ROW SET NEW.username = OLD.username",
				"INSERT INTO users VALUES (4, 'old')",
				"INSERT INTO guarded VALUES (4, 'old')",
			} {
				if _, err := db.Exec(q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			dd, err := (&mysql.MySQL{}).Detect(context.Background(), db)
			if err != nil {
				t.Fatal(err)
			}
			be := &sqlBackend{db: db, d: dd}

			// edit opens the form on the record with the given key, types
			// "!" after the current username and presses F2.
			edit := func(table, key, current string) (*Form, []exec.Message) {
				tbl, err := be.Describe(meta.Path{Database: itDB, Object: table})
				if err != nil {
					t.Fatal(err)
				}
				var msgs []exec.Message
				f := New(Options{Table: tbl, Mode: ModeEdit, Backend: be,
					Columns: []exec.ColumnInfo{{Name: "id"}, {Name: "username"}}, Row: exec.Row{key, current},
					OnMessage: func(m exec.Message) { msgs = append(msgs, m) }})
				f.FocusField("username")
				f.HandleKey(tcell.NewEventKey(tcell.KeyRune, '!', tcell.ModNone))
				return f, msgs
			}
			save := func(f *Form, msgs *[]exec.Message) {
				f.opts.OnMessage = func(m exec.Message) { *msgs = append(*msgs, m) }
				f.HandleKey(tcell.NewEventKey(tcell.KeyF2, 0, tcell.ModNone))
			}
			lastErr := func(msgs []exec.Message) string {
				for i := len(msgs) - 1; i >= 0; i-- {
					if msgs[i].Err != nil {
						return msgs[i].Err.Error()
					}
				}
				return ""
			}

			// Trigger resets the value.
			var msgs []exec.Message
			f, _ := edit("guarded", "4", "old")
			save(f, &msgs)
			want := "UPDATE changed nothing although the record exists and differs: the server rejected the change silently (trigger, rule or row security on " + itDB + ".guarded); UPDATE trigger(s): trg_keep_username"
			if got := lastErr(msgs); got != want {
				t.Fatalf("trigger: %q\nwant %q", got, want)
			}
			if f.Closed() {
				t.Fatal("form must stay open")
			}

			// Record deleted meanwhile.
			msgs = nil
			f, _ = edit("users", "4", "old")
			if _, err := db.Exec("DELETE FROM users WHERE id = 4"); err != nil {
				t.Fatal(err)
			}
			save(f, &msgs)
			want = "UPDATE changed nothing: no record with id = 4 in " + itDB + ".users (deleted, or its key was changed meanwhile)"
			if got := lastErr(msgs); got != want {
				t.Fatalf("deleted: %q\nwant %q", got, want)
			}

			// Record already has the new value (changed by someone else).
			msgs = nil
			if _, err := db.Exec("INSERT INTO users VALUES (4, 'old')"); err != nil {
				t.Fatal(err)
			}
			f, _ = edit("users", "4", "old")
			if _, err := db.Exec("UPDATE users SET username = 'old!' WHERE id = 4"); err != nil {
				t.Fatal(err)
			}
			save(f, &msgs)
			if !f.Closed() || lastErr(msgs) != "" {
				t.Fatalf("already equal: closed=%v err=%q", f.Closed(), lastErr(msgs))
			}
			var info bool
			for _, m := range msgs {
				info = info || strings.Contains(m.Info, "no change: the record already has these values")
			}
			if !info {
				t.Fatalf("no info message: %+v", msgs)
			}
		})
	}
}
