package editor

import "testing"

// Text copied or cut in one editor tab can be pasted in another (owner
// request 2026-12-04): the tabs share one kill ring.
func TestCopyPasteAcrossTabs(t *testing.T) {
	tabs := NewTabs()
	a := tabs.AddScratch("a", "SELECT 1")
	b := tabs.AddScratch("b", "")
	a.Editor.SelectAll()
	if !a.Editor.Copy() {
		t.Fatal("copy failed")
	}
	if !b.Editor.PasteLast() || b.Editor.Text() != "SELECT 1" {
		t.Fatalf("paste in tab b: %q", b.Editor.Text())
	}
	c := tabs.OpenFile("file:x", "x", "FROM t", nil)
	c.Editor.SelectAll()
	if !c.Editor.Cut() || c.Editor.Text() != "" {
		t.Fatalf("cut: %q", c.Editor.Text())
	}
	if !a.Editor.PasteLast() || a.Editor.LastKill() != "FROM t" {
		t.Fatalf("paste of a cut from another tab: %q", a.Editor.Text())
	}
	// A stand-alone editor keeps its own buffer.
	if New().PasteLast() {
		t.Fatal("a stand-alone editor sees the tabs' buffer")
	}
}

// A tab with a session of its own keeps its dialect's lexer and splitter
// when the current path changes (A32); Unpin follows the path again.
func TestPinDialect(t *testing.T) {
	tabs := NewTabs()
	a := tabs.AddScratch("a", "")
	b := tabs.AddScratch("b", "")
	tabs.Pin(a, "tsql", nil)
	tabs.SetLexer("mysql")
	if a.Editor.lexerName != "tsql" || b.Editor.lexerName != "mysql" {
		t.Fatalf("lexers: a=%s b=%s", a.Editor.lexerName, b.Editor.lexerName)
	}
	tabs.Unpin(a)
	if a.Editor.lexerName != "mysql" {
		t.Fatalf("after Unpin: %s", a.Editor.lexerName)
	}
}

// Consecutive kills in two tabs do not merge into one entry.
func TestKillsInTwoTabsDoNotMerge(t *testing.T) {
	tabs := NewTabs()
	a := tabs.AddScratch("a", "one")
	b := tabs.AddScratch("b", "two")
	a.Editor.SelectAll()
	a.Editor.Cut()
	b.Editor.SelectAll()
	b.Editor.Cut()
	if a.Editor.LastKill() != "two" {
		t.Fatalf("last kill %q", a.Editor.LastKill())
	}
}
