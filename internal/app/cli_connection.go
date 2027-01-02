package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// What the command line does about a connection besides making it. The running LendSpare does the
// work where there is one: it keeps the folder settings in memory, so a change of files.json made
// beside it would be lost with its next save.

// inProcess answers like the settings page's API, without a running LendSpare.
type inProcess struct{ s *settingsServer }

func (p inProcess) get(path string, out any) error { return p.do(http.MethodGet, path, nil, out) }

func (p inProcess) post(path string, body, out any) error {
	return p.do(http.MethodPost, path, body, out)
}

func (p inProcess) do(method, path string, body, out any) error {
	r, err := http.NewRequest(method, "http://127.0.0.1"+path, nil)
	if err != nil {
		return err
	}
	var m map[string]any
	b, _ := json.Marshal(body)
	_ = json.Unmarshal(b, &m)
	res, err := p.s.api(r, m)
	if err != nil || out == nil {
		return err
	}
	b, _ = json.Marshal(res)
	return json.Unmarshal(b, out)
}

// localOrSelf: the running LendSpare, else this process on the same files.
func localOrSelf(a *app) (api localCaller, running bool) {
	if l, err := openLocalAPI(); err == nil && l.get("/api/state", nil) == nil {
		return l, true
	}
	return inProcess{&settingsServer{app: a, files: a.files, state: func() map[string]any { return nil }}}, false
}

// findConnection takes what a person would type: the id, the beginning of it, or the host when
// there is one connection to it (one that the site has ended counts only when there is no other).
func findConnection(st *cliState, arg string) (cliConnection, error) {
	var hit, live []cliConnection
	for _, c := range st.Connections {
		if c.ID == arg {
			return c, nil
		}
		if len(arg) >= 4 && strings.HasPrefix(c.ID, strings.ToLower(arg)) || strings.EqualFold(c.Host, arg) {
			hit = append(hit, c)
			if c.State != stateDisconnected {
				live = append(live, c)
			}
		}
	}
	if len(live) > 0 {
		hit = live
	}
	switch len(hit) {
	case 0:
		return cliConnection{}, fmt.Errorf("no connection %q (see `lendspare connections`)", arg)
	case 1:
		return hit[0], nil
	}
	return cliConnection{}, fmt.Errorf("%q is more than one connection: give the id (see `lendspare connections`)", arg)
}

// connName is a connection in a command to type: its host when that is enough.
func connName(st *cliState, c cliConnection) string {
	if one, err := findConnection(st, c.Host); err == nil && one.ID == c.ID {
		return c.Host
	}
	return c.ID
}

func cliDisconnect(api localCaller, arg string, w io.Writer) error {
	st, err := loadState(api)
	if err != nil {
		return err
	}
	c, err := findConnection(st, arg)
	if err != nil {
		return err
	}
	var out struct {
		Notice string `json:"notice"`
	}
	if err := api.post("/api/connections/disconnect", map[string]any{"id": c.ID}, &out); err != nil {
		return err
	}
	fmt.Fprintf(w, "Disconnected from %s.\n", c.Host)
	if out.Notice != "" {
		fmt.Fprintln(w, out.Notice)
	}
	return nil
}

// afterConnect says what to do next, and asks about the folders this account had before; ask is
// nil when nobody is there to answer.
func afterConnect(api localCaller, running bool, id string, ask *bufio.Reader, w io.Writer) error {
	st, err := loadState(api)
	if err != nil {
		return err
	}
	c, err := findConnection(st, id)
	if err != nil {
		return err
	}
	name := connName(st, c)
	fmt.Fprintf(w, "\nConnected to %s.\n", c.Host)
	if len(c.Former) > 0 {
		if err := askFormer(api, c, name, ask, w); err != nil {
			return err
		}
	}
	fmt.Fprintln(w, "It can use only what you allow here:")
	if contains(c.Scopes, scopeCompute) {
		fmt.Fprintf(w, "  computing: lendspare compute %s on\n", name)
	}
	if contains(c.Scopes, scopeFiles) {
		fmt.Fprintf(w, "  a folder:  lendspare folders add <path>, then lendspare folders grant <name> %s\n", name)
	}
	if !running {
		fmt.Fprintln(w, "LendSpare is not running now: start it with `lendspare`. `lendspare autostart on` starts it at every login.")
	}
	return nil
}

// askFormer: only a typed yes or no settles it, as on the settings page; otherwise it stays open.
func askFormer(api localCaller, c cliConnection, name string, ask *bufio.Reader, w io.Writer) error {
	fmt.Fprintf(w, "\nBefore you disconnected, %s could use these folders: %s.\n", c.Host, strings.Join(c.Former, ", "))
	answer := ""
	if ask != nil {
		fmt.Fprint(w, "Share them with it again? [y/n, Enter: decide later] ")
		answer, _ = ask.ReadString('\n')
		answer = strings.ToLower(strings.TrimSpace(answer))
	}
	switch answer {
	case "y", "yes":
		return settleFormer(api, c, c.Former, w)
	case "n", "no":
		return settleFormer(api, c, nil, w)
	}
	fmt.Fprintf(w, "To share them again: lendspare folders again %s\n", name)
	return nil
}

func settleFormer(api localCaller, c cliConnection, names []string, w io.Writer) error {
	if err := api.post("/api/shares/former", map[string]any{"connection": c.ID, "names": append([]string{}, names...)}, nil); err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Fprintf(w, "None of them is shared with %s.\n", c.Host)
	} else {
		fmt.Fprintf(w, "Shared with %s again: %s.\n", c.Host, strings.Join(names, ", "))
	}
	return nil
}

// cliFoldersAgain is `folders again <connection> [none | <name>...]`.
func cliFoldersAgain(st *cliState, args []string, api localCaller, w io.Writer) error {
	c, err := findConnection(st, args[0])
	if err != nil {
		return err
	}
	if len(c.Former) == 0 {
		fmt.Fprintf(w, "%s had no folders before that it does not have now.\n", c.Host)
		return nil
	}
	names := args[1:]
	switch {
	case len(names) == 0:
		names = c.Former
	case len(names) == 1 && names[0] == "none":
		names = nil
	}
	for _, n := range names {
		if !containsFold(c.Former, n) {
			return fmt.Errorf("%s did not have the folder %q before (it had: %s)", c.Host, n, strings.Join(c.Former, ", "))
		}
	}
	return settleFormer(api, c, names, w)
}

// printFormer: folders waiting for the person's word after a reconnect.
func printFormer(st *cliState, w io.Writer) {
	for _, c := range st.Connections {
		if len(c.Former) > 0 {
			name := connName(st, c)
			fmt.Fprintf(w, "! Before you disconnected, %s could use: %s. Again? `lendspare folders again %s` (or `again %s none`)\n",
				c.Host, strings.Join(c.Former, ", "), name, name)
		}
	}
}

// hostsOf names connections by their hosts. A grant of a connection that is gone opens nothing and
// is left out.
func hostsOf(st *cliState, ids []string) []string {
	out := []string{}
	for _, id := range ids {
		for _, c := range st.Connections {
			if c.ID == id {
				out = append(out, connName(st, c))
			}
		}
	}
	return out
}
