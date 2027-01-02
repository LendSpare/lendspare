package app

import (
	"strings"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// The settings page's calls about connections. They are reached only with the page's token and
// a matching Origin (settings.go), so no web page can make them. A lendspare:// link arrives here
// too (POST /api/deeplink, from a second LendSpare process) and can do one thing: open a
// confirmation the person must answer.

func (s *settingsServer) connectionsAPI(method, path string, body map[string]any) (out any, handled bool, err error) {
	a := s.app
	if a == nil {
		return nil, false, nil
	}
	switch method + " " + path {
	case "POST /api/deeplink":
		v, err := a.pair.fromDeepLink(strField(body, "url"))
		if err == nil {
			openSettingsPage()
		}
		return v, true, err
	case "POST /api/connect/start":
		v, err := a.pair.startDevice(strField(body, "provider"))
		return v, true, err
	case "POST /api/connect/code":
		v, err := a.pair.fromCode(strField(body, "provider"), strField(body, "code"))
		return v, true, err
	case "POST /api/connect/allow":
		v, err := a.pair.allow(strField(body, "id"))
		return v, true, err
	case "POST /api/connect/cancel":
		return map[string]any{"ok": true}, true, a.pair.cancel(strField(body, "id"))
	case "POST /api/connections/pause":
		return map[string]any{"ok": true}, true, a.mgr.setPaused(strField(body, "id"), boolField(body, "paused"))
	case "POST /api/connections/compute":
		c, ok := a.mgr.get(strField(body, "id"))
		if !ok || !c.has(scopeCompute) {
			return nil, true, errT("settings.noComputePermission")
		}
		return map[string]any{"ok": true}, true, a.mgr.setCompute(c.ID, boolField(body, "enabled"))
	case "POST /api/connections/disconnect":
		notice, err := a.mgr.disconnect(strField(body, "id"))
		return map[string]any{"ok": err == nil, "notice": notice}, true, err
	case "POST /api/shares/grant":
		c, ok := a.mgr.get(strField(body, "connection"))
		if !ok || !c.has(scopeFiles) {
			return nil, true, errT("settings.noFolderPermission")
		}
		if s.files == nil {
			return nil, true, errT("settings.filesNotStarted")
		}
		return map[string]any{"ok": true}, true, s.files.store.setGrant(strField(body, "name"), c.ID, boolField(body, "granted"), accountKey(c))
	case "POST /api/shares/former": // share these again after a reconnect; no names: none of them
		c, ok := a.mgr.get(strField(body, "connection"))
		if !ok || !c.has(scopeFiles) || !a.mgr.usable(c) {
			return nil, true, errT("settings.noFolderPermission")
		}
		if s.files == nil {
			return nil, true, errT("settings.filesNotStarted")
		}
		return map[string]any{"ok": true}, true, s.files.store.settleFormer(c.ID, accountKey(c), a.mgr.deadTwins(c), strList(body, "names"))
	case "POST /api/deeplink-handler":
		on := boolField(body, "enabled")
		if err := a.mgr.setDeepLink(on); err != nil {
			return nil, true, err
		}
		if on {
			return map[string]any{"ok": true}, true, registerLink()
		}
		return map[string]any{"ok": true}, true, unregisterLink()
	}
	return nil, false, nil
}

// offer is what a connection's provider may use on this computer right now. With nothing in it
// the provider is not contacted at all (capsFor, runFiles), so its website shows no live computer.
type offer struct {
	compute bool
	folders []string
}

func (o offer) nothing() bool { return !o.compute && len(o.folders) == 0 }

func (a *app) offers(c connection) offer {
	o := offer{folders: []string{}}
	if !a.mgr.usable(c) || c.Paused {
		return o
	}
	o.compute = c.Compute && c.has(scopeCompute)
	if a.files != nil && c.has(scopeFiles) {
		for _, s := range a.files.store.snapshot().Shares {
			if s.Enabled && s.grantedTo(c.ID) {
				o.folders = append(o.folders, s.Name)
			}
		}
	}
	return o
}

// formerFolders: what this account had before it was connected again, to offer once more.
func (a *app) formerFolders(c connection) []string {
	if a.files == nil || !c.has(scopeFiles) || !a.mgr.usable(c) || c.Account == "" {
		return []string{}
	}
	return a.files.store.formerShares(c.ID, accountKey(c), a.mgr.deadTwins(c))
}

// folderConnections checks the sites chosen for a new folder.
func (s *settingsServer) folderConnections(ids []string) error {
	for _, id := range ids {
		if s.app == nil {
			return errT("settings.noFolderPermission")
		}
		if c, ok := s.app.mgr.get(id); !ok || !c.has(scopeFiles) {
			return errT("settings.noFolderPermission")
		}
	}
	return nil
}

// connectionsState is added to the page's state.
func (s *settingsServer) connectionsState(out map[string]any) {
	a := s.app
	if a == nil {
		return
	}
	conns, computing := []map[string]any{}, false
	for _, c := range a.mgr.list() {
		v, o := a.mgr.view(c), a.offers(c)
		v["offersCompute"], v["offersFolders"], v["offersNothing"] = o.compute, o.folders, o.nothing()
		v["formerFolders"] = a.formerFolders(c)
		conns, computing = append(conns, v), computing || o.compute
	}
	out["connections"] = conns
	if !computing {
		out["computingOff"] = i18n.T("status.computingOff") // no connection is offered it
	}
	out["pending"] = a.pair.list()
	provs := []string{}
	for _, o := range a.mgr.policy.providers() {
		provs = append(provs, strings.TrimPrefix(strings.TrimPrefix(o, "https://"), "http://"))
	}
	out["providers"] = provs
	out["deepLink"] = a.mgr.deepLinkEnabled()
	out["device"] = a.mgr.device().ID
}
