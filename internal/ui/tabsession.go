package ui

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dbcc/internal/exec"
	"dbcc/internal/script"
	"dbcc/internal/session"
	"dbcc/internal/ui/editor"
)

// Execution context per editor tab (A32, owner request 2026-12-04): every
// tab runs its SQL in a database session of its own — its own connection
// with its own current database (USE), session variables, temporary
// tables and transaction. The session is opened when the tab runs SQL for
// the first time — on the profile and database of the current path; an
// object tab on its object's, a scratch saved under a connection on that
// connection — forked from the profile's session, so no password is asked
// again and an SSH tunnel is shared. cd and the tree do not move it
// afterwards; only USE in the tab does. The tab's lexer and splitter
// follow the session's dialect. Closing the tab closes the session (an
// open transaction is asked about first); results it produced stay but
// can no longer be re-run or paged.
//
// Threads: tabSess, closedTabs and running are guarded by a.mu. Sessions
// are opened, asked about and closed on the worker, which runs one job at
// a time — so a close job runs after the tab's statement in flight.

// errTabClosed: a run queued before its tab was closed.
var errTabClosed = errors.New("the editor tab was closed")

// tabSessionOf returns the session of tab, or nil before its first run.
func (a *App) tabSessionOf(tab *editor.Tab) *session.Session {
	if tab == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tabSess[tab]
}

// tabSession returns the session of tab, opening it on the first run
// (worker goroutine).
func (a *App) tabSession(tab *editor.Tab) (*session.Session, error) {
	a.mu.Lock()
	s, closed := a.tabSess[tab], a.closedTabs[tab]
	a.mu.Unlock()
	if closed {
		return nil, errTabClosed
	}
	if s != nil {
		return s, nil
	}
	parent, db, schema, err := a.tabSessionTarget(tab)
	if err != nil {
		return nil, err
	}
	s, err = parent.Fork(context.Background(), db, schema)
	if err != nil {
		return nil, fmt.Errorf("open a session for %s: %w", tab.Title, err)
	}
	a.mu.Lock()
	if a.closedTabs[tab] { // closed while the session was opened
		a.mu.Unlock()
		s.Close()
		return nil, errTabClosed
	}
	a.tabSess[tab] = s
	a.mu.Unlock()
	lexer, splitter := s.Dialect.LexerName(), s.Dialect.Splitter()
	a.ui(func() { a.editors.Pin(tab, lexer, splitter) })
	a.message(exec.Message{Time: time.Now(), Info: fmt.Sprintf("%s: own session on %s", tab.Title, s.Path()), Affected: -1, Returned: -1})
	return s, nil
}

// tabSessionTarget is where a tab's session opens: an object tab on its
// object, a scratch saved under a connection on that connection (on the
// current path's database when the path is on that connection), any other
// tab on the current path.
func (a *App) tabSessionTarget(tab *editor.Tab) (parent *session.Session, db, schema string, err error) {
	ctx := context.Background()
	if ref, ok := tab.Object.(*script.ObjectRef); ok && ref.Path.Conn != "" {
		p, err := a.ws.Open(ctx, ref.Path.Conn)
		if err != nil {
			return nil, "", "", err
		}
		return p, ref.Path.Database, ref.Path.Schema, nil
	}
	path := a.ws.Path()
	if tab.Kind == editor.KindScratch && tab.Conn != "" && tab.Conn != editor.NoConnection && tab.Conn != path.Conn {
		if _, err := a.cfg.Profile(tab.Conn); err == nil {
			p, err := a.ws.Open(ctx, tab.Conn)
			if err != nil {
				return nil, "", "", err
			}
			return p, "", "", nil // the profile's database
		}
	}
	cur := a.ws.Current()
	if cur == nil {
		return nil, "", "", errors.New("no connection: F2 opens the connections")
	}
	return cur, path.Database, path.Schema, nil
}

// releaseTabSession marks tab closed (a queued first run of it opens no
// session) and closes its session on the worker, after a statement of the
// tab that may still run there.
func (a *App) releaseTabSession(tab *editor.Tab) {
	a.mu.Lock()
	a.closedTabs[tab] = true
	s := a.tabSess[tab]
	delete(a.tabSess, tab)
	if s != nil {
		delete(a.runners, s)
		a.closing[s] = true // shutdown closes it if the job does not run
	}
	a.mu.Unlock()
	if s == nil {
		return
	}
	closeIt := func() {
		s.Close()
		a.mu.Lock()
		delete(a.closing, s)
		a.mu.Unlock()
	}
	go func() {
		select {
		case a.jobs <- closeIt:
		case <-a.quit:
			closeIt()
		}
	}()
}

// sessionLabel names a session in questions: the profile, and for a tab's
// session the tab.
func (a *App) sessionLabel(s *session.Session) string {
	for tab, ts := range a.tabSessions() {
		if ts == s {
			return s.Profile.Name + " (editor tab " + tab.Title + ")"
		}
	}
	return s.Profile.Name
}

// askTxnsOf asks about every open transaction of a profile — its tabs'
// sessions and its own — before anything is closed; Stay returns errStay
// and nothing has been closed (worker goroutine).
func (a *App) askTxnsOf(profile string, what string) error {
	var list []*session.Session
	for _, s := range a.tabSessions() {
		if s.Profile.Name == profile {
			list = append(list, s)
		}
	}
	if s := a.ws.Sessions()[profile]; s != nil {
		list = append(list, s)
	}
	for _, s := range list {
		if s.TxnOpen() {
			if err := a.txnAsk(s, what); err != nil {
				return err
			}
		}
	}
	return nil
}

// closeTabSessionsOf closes the tab sessions of a profile before the
// profile's own session closes (they share its SSH tunnel). The tabs stay
// and open a new session on their next run (worker goroutine).
func (a *App) closeTabSessionsOf(profile string) {
	for tab, s := range a.tabSessions() {
		if s.Profile.Name != profile {
			continue
		}
		a.mu.Lock()
		delete(a.tabSess, tab)
		delete(a.runners, s)
		a.mu.Unlock()
		s.Close()
		a.ui(func() { a.editors.Unpin(tab) })
		a.message(exec.Message{Time: time.Now(), Info: fmt.Sprintf("%s: session closed (%s disconnected); the next run opens a new one", tab.Title, profile), Affected: -1, Returned: -1})
	}
}

// tabSessions returns a copy of the tab sessions.
func (a *App) tabSessions() map[*editor.Tab]*session.Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[*editor.Tab]*session.Session, len(a.tabSess))
	for t, s := range a.tabSess {
		out[t] = s
	}
	return out
}

// allSessions are the profiles' sessions and the tabs' sessions.
func (a *App) allSessions() []*session.Session {
	var out []*session.Session
	for _, s := range a.ws.Sessions() {
		out = append(out, s)
	}
	for _, s := range a.tabSessions() {
		out = append(out, s)
	}
	return out
}

// closeEditorTab closes a tab (UI goroutine). closeTab closes it in the
// editor and reports whether it closed (a scratch that cannot be saved
// stays, with its session). A tab with a session is closed through the
// worker: a statement of it still running finishes first, then an open
// transaction is asked about.
func (a *App) closeEditorTab(tab *editor.Tab, closeTab func() bool) {
	s := a.tabSessionOf(tab)
	if s == nil {
		if closeTab() {
			a.releaseTabSession(tab)
		}
		return
	}
	a.do(func() {
		if s.TxnOpen() {
			if err := a.txnAsk(s, "close "+tab.Title); err != nil {
				return
			}
		}
		a.ui(func() {
			if closeTab() {
				a.releaseTabSession(tab)
			}
		})
	})
}

// runningSession is the session a statement of an editor tab runs on (F8
// cancels it), else the current path's session.
func (a *App) runningSession() *session.Session {
	a.mu.Lock()
	s := a.running
	a.mu.Unlock()
	if s != nil {
		return s
	}
	return a.ws.Current()
}

// allTabSessionList lists the open tab sessions.
func (a *App) allTabSessionList() []*session.Session {
	var out []*session.Session
	for _, s := range a.tabSessions() {
		out = append(out, s)
	}
	return out
}
