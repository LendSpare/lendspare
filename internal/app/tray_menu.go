//go:build windows || (darwin && cgo)

package app

import (
	"os"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// What the tray menus show about connections, shared by the Windows and macOS front ends.
// Every connection is always listed, however many there are.

const idConnBase = 100 // menu ids from here up: one pause/resume item per connection

type trayConn struct {
	id, label string
	paused    bool
	canPause  bool
}

func trayConnections() []trayConn {
	a := appInst
	if a == nil {
		return nil
	}
	out := []trayConn{}
	for _, c := range a.mgr.list() {
		state := "connected"
		switch {
		case c.State != stateConnected:
			state = "disconnected"
		case a.mgr.blockReason(c) != "":
			state = "blocked"
		case c.Paused:
			state = "paused"
		case a.offers(c).nothing():
			state = "nothing"
		}
		out = append(out, trayConn{id: c.ID, label: connLabel(state, hostOf(c.Origin), serviceName(c.Service)),
			paused: c.Paused, canPause: a.mgr.usable(c)}) // a blocked connection runs nothing, so there is nothing to pause
	}
	return out
}

// connLabel is a connection's line in the tray menu.
func connLabel(state, host, service string) string {
	switch state {
	case "disconnected":
		return i18n.T("tray.connection.disconnected", "host", host, "service", service)
	case "blocked":
		return i18n.T("tray.connection.blocked", "host", host, "service", service)
	case "paused":
		return i18n.T("tray.connection.paused", "host", host, "service", service)
	case "nothing":
		return i18n.T("tray.connection.nothing", "host", host, "service", service)
	}
	return i18n.T("tray.connection.connected", "host", host, "service", service)
}

// toggleConnection pauses or resumes the connection behind menu item cmd.
func toggleConnection(cmd int) {
	conns := trayConnections()
	i := cmd - idConnBase
	if a := appInst; a != nil && i >= 0 && i < len(conns) && conns[i].canPause {
		_ = a.mgr.setPaused(conns[i].id, !conns[i].paused)
	}
}

// ensureLink registers the lendspare:// handler for this user unless the person turned it off.
func ensureLink(a *app) {
	if a != nil && a.mgr.deepLinkEnabled() && !linkRegistered() {
		_ = registerLink()
	}
}

// defaultTray: a double-click, or a double-click on a link, runs the tray.
func defaultTray() bool { return len(os.Args) == 1 || startupLink != "" }

// sharesMenuLabel: the tray item, with the questions and connections waiting for the person.
func sharesMenuLabel() string {
	n := 0
	if f := filesSvc; f != nil {
		n += len(f.asker.open())
	}
	if a := appInst; a != nil {
		n += a.pair.pendingCount()
	}
	if n == 0 {
		return i18n.T("tray.shares")
	}
	return i18n.N("tray.sharesWaiting", n)
}

func (p *pairer) pendingCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gcLocked()
	n := 0
	for _, e := range p.pend {
		if !e.done && !e.waiting {
			n++
		}
	}
	return n
}
