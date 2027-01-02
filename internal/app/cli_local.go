package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/LendSpare/lendspare/internal/engine"
)

// The commands for a computer without a screen. Each one asks the running LendSpare through its
// settings server (127.0.0.1, with the token from the private settings-url file - the same way a
// lendspare:// link is handed over), so it can do what the settings page does and nothing more.
// `setup` needs no running LendSpare.

var localCommands = map[string]string{
	"status":    "what LendSpare is doing: computing, graphics cards, connections, folders",
	"pause":     "pause computing; a running job is handed back and nobody is charged",
	"resume":    "resume computing",
	"gpus":      "list the NVIDIA cards; `gpus on|off <number or UUID>...` chooses which LendSpare may use",
	"limits":    "show the limits; `limits --max-temp 80 --busy-load 30 --only-between 22:00-07:00` changes them (`--only-between off`)",
	"compute":   "`compute <connection> on|off`: offer this computer's computing to a connection",
	"folders":   "list shared folders; `folders add <path> [name]`, `remove <name>`, `grant|revoke <name> <connection>`, `again <connection>` (the folders it had before you disconnected), `set <name> write=on delete=off paused=on quota=20GB conflict=ask`",
	"sites":     "list the sites allowed into folders; `sites revoke <key>`",
	"questions": "list what sites are waiting for you to decide; `answer` decides",
	"answer":    "`answer <question id> allow|deny|later` (a file conflict: replace|keep|replace-all)",
	"settings":  "print the settings page's address, and how to open it from another computer",
	"setup":     "check Docker/Podman and the NVIDIA card; `setup --test-gpu` runs a container on the card",
}

// localCaller is the running LendSpare's settings API; tests replace it.
type localCaller interface {
	get(path string, out any) error
	post(path string, body, out any) error
}

type localAPI struct {
	base, token string
	client      *http.Client
}

var errNotRunning = errors.New("LendSpare is not running on this computer - start it first (`lendspare`, or its service)")

func openLocalAPI() (*localAPI, error) {
	b, err := os.ReadFile(settingsURLPath())
	if err != nil {
		return nil, errNotRunning
	}
	parts := strings.SplitN(strings.TrimSpace(string(b)), "#t=", 2)
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "http://127.0.0.1:") {
		return nil, errNotRunning
	}
	l := &localAPI{base: parts[0], token: parts[1], client: &http.Client{Timeout: 60 * time.Second}}
	resp, err := l.client.Get(l.base + "health")
	if err != nil {
		return nil, errNotRunning
	}
	resp.Body.Close()
	return l, nil
}

func (l *localAPI) get(path string, out any) error { return l.do(http.MethodGet, path, nil, out) }

func (l *localAPI) post(path string, body, out any) error {
	return l.do(http.MethodPost, path, body, out)
}

func (l *localAPI) do(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, l.base+strings.TrimPrefix(path, "/"), rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-LendSpare-Token", l.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return errNotRunning
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("LendSpare answered %d (a different version? restart it)", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// cliState is the part of GET /api/state the commands print.
type cliState struct {
	Version string `json:"version"`
	Status  string `json:"status"`
	Jobs    int    `json:"jobs"`
	// UnsafeAutoAllowSites: the running LendSpare was started with --unsafe-auto-allow-sites.
	UnsafeAutoAllowSites bool `json:"unsafeAutoAllowSites"`
	Compute              *struct {
		Paused       bool      `json:"paused"`
		OwnerBusy    bool      `json:"ownerBusy"`
		Hot          bool      `json:"hot"`
		HasGPU       bool      `json:"hasGPU"`
		LastYield    string    `json:"lastYield"`
		MaxTempC     int       `json:"maxTempC"`
		BusyLoadPct  int       `json:"busyLoadPct"`
		HoursFrom    string    `json:"hoursFrom"`
		HoursUntil   string    `json:"hoursUntil"`
		OutsideHours bool      `json:"outsideHours"`
		Cards        []cliCard `json:"cards"`
	} `json:"compute"`
	Firewall []struct {
		Host  string    `json:"host"`
		Since time.Time `json:"since"`
	} `json:"firewall"`
	Connections []cliConnection `json:"connections"`
	Shares      []struct {
		Config  shareConfig `json:"config"`
		State   string      `json:"state"`
		LowDisk *diskSpace  `json:"lowDisk"`
	} `json:"shares"`
	Sites     []siteGrant `json:"sites"`
	Questions []question  `json:"questions"`
}

type cliConnection struct {
	ID      string   `json:"id"`
	Host    string   `json:"host"`
	State   string   `json:"state"`
	Paused  bool     `json:"paused"`
	Compute bool     `json:"compute"`
	Scopes  []string `json:"scopes"`
	Reason  string   `json:"reason"`
	Nothing bool     `json:"offersNothing"`
	Offers  bool     `json:"offersCompute"`
	Former  []string `json:"formerFolders"`
}

type cliCard struct {
	Index      int    `json:"index"`
	UUID       string `json:"uuid"`
	Name       string `json:"name"`
	Allowed    bool   `json:"allowed"`
	UtilPct    int    `json:"utilPct"`
	MemUsedMB  int    `json:"memUsedMB"`
	MemTotalMB int    `json:"memTotalMB"`
	TempC      int    `json:"tempC"`
	Throttling bool   `json:"throttling"`
}

func loadState(api localCaller) (*cliState, error) {
	var st cliState
	return &st, api.get("/api/state", &st)
}

// runLocal runs one of localCommands against the running LendSpare.
func runLocal(name string, args []string, api localCaller, w io.Writer) error {
	switch name {
	case "pause", "resume":
		if err := api.post("/api/compute/pause", map[string]any{"paused": name == "pause"}, nil); err != nil {
			return err
		}
		if name == "pause" {
			fmt.Fprintln(w, "Computing paused. A job that was running is handed back; nobody is charged for it.")
		} else {
			fmt.Fprintln(w, "Computing resumed.")
		}
		return nil
	case "compute":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			return errors.New("usage: lendspare compute <connection> on|off (its id or host: `lendspare connections`)")
		}
		st, err := loadState(api)
		if err != nil {
			return err
		}
		c, err := findConnection(st, args[0])
		if err != nil {
			return err
		}
		if err := api.post("/api/connections/compute", map[string]any{"id": c.ID, "enabled": args[1] == "on"}, nil); err != nil {
			return err
		}
		fmt.Fprintf(w, "Computing for %s: %s.\n", c.Host, args[1])
		return nil
	case "answer":
		if len(args) != 2 {
			return errors.New("usage: lendspare answer <question id> allow|deny|later|replace|keep|replace-all")
		}
		if args[1] == "later" { // it stays open
			fmt.Fprintln(w, "It stays in `lendspare questions`.")
			return nil
		}
		if err := api.post("/api/answer", map[string]any{"id": args[0], "answer": args[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintln(w, "Answered.")
		return nil
	case "settings":
		return cliSettings(w)
	}
	st, err := loadState(api)
	if err != nil {
		return err
	}
	switch name {
	case "status":
		printStatus(st, w)
	case "gpus":
		return cliGPUs(st, args, api, w)
	case "limits":
		return cliLimits(st, args, api, w)
	case "folders":
		return cliFolders(st, args, api, w)
	case "sites":
		return cliSites(st, args, api, w)
	case "questions":
		printQuestions(st, w)
	}
	return nil
}

func printStatus(st *cliState, w io.Writer) {
	fmt.Fprintf(w, "LendSpare %s: %s\n", st.Version, st.Status)
	if st.UnsafeAutoAllowSites {
		fmt.Fprintf(w, "! UNSAFE: started with --%s - sites are allowed into shared folders WITHOUT asking you\n", unsafeAutoAllowFlag)
	}
	for _, f := range st.Firewall {
		fmt.Fprintf(w, "! Blocked by a firewall or antivirus since %s: %s - allow this program to connect out (HTTPS)\n", f.Since.Local().Format("15:04"), f.Host)
	}
	if c := st.Compute; c != nil {
		state := "on"
		switch {
		case c.Paused:
			state = "paused (`lendspare resume`)"
		case c.OutsideHours:
			state = "idle: outside your computing hours (only between " + c.HoursFrom + " and " + c.HoursUntil + ")"
		case c.OwnerBusy:
			state = "stepped aside: you are using the graphics card"
		case c.Hot:
			state = "graphics card too hot: no GPU work until it cools"
		case !anyOffers(st):
			state = "off: offered to no connection (`lendspare compute <connection> on`)"
		}
		fmt.Fprintf(w, "Computing: %s\n", state)
		if c.LastYield != "" {
			fmt.Fprintf(w, "Last handed back: %s\n", c.LastYield)
		}
		printCards(c.Cards, c.HasGPU, w)
		fmt.Fprintf(w, "Limits: no GPU work from %d °C; between jobs, other programs' load above %d %% is yours\n", c.MaxTempC, c.BusyLoadPct)
		fmt.Fprintf(w, "Computing hours: %s\n", hoursLabel(c.HoursFrom, c.HoursUntil))
	}
	if len(st.Connections) == 0 {
		fmt.Fprintln(w, "Connections: none (`lendspare connect`)")
	} else {
		fmt.Fprintln(w, "Connections:")
		for _, c := range st.Connections {
			state := c.State
			if c.Paused {
				state = "paused"
			} else if state == stateConnected && c.Nothing {
				state = "paired, nothing shared yet"
			}
			line := fmt.Sprintf("  %s  %s  %s", c.ID, c.Host, state)
			if containsFold(c.Scopes, scopeCompute) {
				line += "  computing=" + onOff(c.Compute)
			}
			if c.Reason != "" {
				line += "  (" + c.Reason + ")"
			}
			fmt.Fprintln(w, line)
		}
	}
	printFormer(st, w)
	if len(st.Shares) > 0 {
		fmt.Fprintf(w, "Folders: %d (`lendspare folders`)\n", len(st.Shares))
	}
	for _, s := range st.Shares {
		if s.LowDisk != nil {
			fmt.Fprintf(w, "! Low disk space for shared folder %s: %s\n", s.Config.Name, s.LowDisk.text())
		}
	}
	if n := len(st.Questions); n > 0 {
		fmt.Fprintf(w, "! %d question(s) waiting for you: `lendspare questions`\n", n)
	}
}

func anyOffers(st *cliState) bool {
	for _, c := range st.Connections {
		if c.Offers {
			return true
		}
	}
	return false
}

func printCards(cards []cliCard, hasGPU bool, w io.Writer) {
	if !hasGPU || len(cards) == 0 {
		fmt.Fprintln(w, "Graphics cards: no NVIDIA card seen - jobs that need one are not taken")
		return
	}
	fmt.Fprintln(w, "Graphics cards ([x] LendSpare may use it):")
	for _, c := range cards {
		mark := "[ ]"
		if c.Allowed {
			mark = "[x]"
		}
		line := fmt.Sprintf("  %s %d  %s  load %s  memory %s  %s", mark, c.Index, c.Name, unit(c.UtilPct, " %"), gb(c.MemUsedMB, c.MemTotalMB), unit(c.TempC, " °C"))
		if c.Throttling {
			line += "  SLOWING ITSELF DOWN (heat or power)"
		}
		fmt.Fprintf(w, "%s\n      %s\n", line, c.UUID)
	}
}

func cliGPUs(st *cliState, args []string, api localCaller, w io.Writer) error {
	if st.Compute == nil {
		return errNoCompute
	}
	if len(args) == 0 {
		printCards(st.Compute.Cards, st.Compute.HasGPU, w)
		return nil
	}
	if (args[0] != "on" && args[0] != "off") || len(args) < 2 {
		return errors.New("usage: lendspare gpus on|off <number or UUID>... (or `all`)")
	}
	var picked []cliCard
	for _, a := range args[1:] {
		found := false
		for _, c := range st.Compute.Cards {
			if a == "all" || a == strconv.Itoa(c.Index) || strings.EqualFold(a, c.UUID) {
				picked, found = append(picked, c), true
			}
		}
		if !found {
			return fmt.Errorf("no card %q (see `lendspare gpus`)", a)
		}
	}
	for _, c := range picked {
		if err := api.post("/api/compute/gpus", map[string]any{"uuid": c.UUID, "enabled": args[0] == "on"}, nil); err != nil {
			return err
		}
		if args[0] == "on" {
			fmt.Fprintf(w, "GPU %d (%s): LendSpare may use it.\n", c.Index, c.Name)
		} else {
			fmt.Fprintf(w, "GPU %d (%s): yours alone. A job running on it is handed back.\n", c.Index, c.Name)
		}
	}
	return nil
}

func cliLimits(st *cliState, args []string, api localCaller, w io.Writer) error {
	if st.Compute == nil {
		return errNoCompute
	}
	temp, load := st.Compute.MaxTempC, st.Compute.BusyLoadPct
	if len(args) == 0 {
		fmt.Fprintf(w, "No GPU work from %d °C (--max-temp); between jobs, other programs' load above %d %% means you are using the card (--busy-load).\n", temp, load)
		fmt.Fprintf(w, "Computing hours: %s (--only-between HH:MM-HH:MM, or off).\n", hoursLabel(st.Compute.HoursFrom, st.Compute.HoursUntil))
		return nil
	}
	var setCard bool
	var hours map[string]any
	for i := 0; i < len(args); i++ {
		name, val, ok := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if !ok && i+1 < len(args) {
			i++
			val = args[i]
		}
		if name == "only-between" {
			from, until, found := strings.Cut(val, "-")
			if val != "off" && (!found || from == "" || until == "") {
				return errors.New("--only-between: HH:MM-HH:MM, or off")
			}
			hours = map[string]any{"from": from, "until": until}
			if val == "off" {
				hours = map[string]any{"from": "", "until": ""}
			}
			continue
		}
		n, err := strconv.Atoi(val)
		if err != nil {
			return fmt.Errorf("%s: a whole number", args[i])
		}
		switch name {
		case "max-temp":
			temp = n
		case "busy-load":
			load = n
		default:
			return errors.New("usage: lendspare limits [--max-temp 50..95] [--busy-load 5..95] [--only-between HH:MM-HH:MM|off]")
		}
		setCard = true
	}
	if setCard {
		if err := api.post("/api/compute/limits", map[string]any{"maxTempC": temp, "busyLoadPct": load}, nil); err != nil {
			return err
		}
		fmt.Fprintf(w, "Saved: no GPU work from %d °C; other programs' load above %d %% is yours.\n", temp, load)
	}
	if hours != nil {
		if err := api.post("/api/compute/hours", hours, nil); err != nil {
			return err
		}
		fmt.Fprintf(w, "Saved: computing hours: %s. A running job finishes; shared folders are not affected.\n",
			hoursLabel(fmt.Sprint(hours["from"]), fmt.Sprint(hours["until"])))
	}
	return nil
}

func hoursLabel(from, until string) string {
	if from == "" && until == "" {
		return "any time"
	}
	return "only between " + from + " and " + until + " (this computer's time)"
}

func cliFolders(st *cliState, args []string, api localCaller, w io.Writer) error {
	if len(args) == 0 {
		if len(st.Shares) == 0 {
			fmt.Fprintln(w, "No shared folders. `lendspare folders add <path>` shares one.")
			return nil
		}
		for _, s := range st.Shares {
			c := s.Config
			fmt.Fprintf(w, "%s  %s  paused=%s write=%s delete=%s  %s\n", c.Name, c.Path, onOff(!c.Enabled), onOff(c.Writable), onOff(c.AllowDelete), s.State)
			if s.LowDisk != nil {
				fmt.Fprintf(w, "    ! low disk space: %s\n", s.LowDisk.text())
			}
			if hosts := hostsOf(st, c.Connections); len(hosts) == 0 {
				fmt.Fprintln(w, "    shared with no site yet: `lendspare folders grant "+shellWord(c.Name)+" <connection>`")
			} else {
				fmt.Fprintln(w, "    shared with: "+strings.Join(hosts, ", "))
			}
			fmt.Fprintf(w, "    quota=%s conflict=%s programs=%s hidden=%s\n", strings.ReplaceAll(humanSize(quotaOf(c)), " ", ""), firstNonEmpty(c.OnConflict, conflictAsk), onOff(c.AllowPrograms), onOff(c.AllowHidden))
		}
		printFormer(st, w)
		return nil
	}
	switch {
	case args[0] == "add" && (len(args) == 2 || len(args) == 3):
		// The running LendSpare has another current folder than this terminal.
		path, err := filepath.Abs(args[1])
		if err != nil {
			return err
		}
		name := ""
		if len(args) == 3 {
			name = args[2]
		}
		var out struct {
			Share shareConfig `json:"share"`
		}
		if err := api.post("/api/shares", map[string]any{"path": path, "name": name, "typed": true}, &out); err != nil {
			return err
		}
		fmt.Fprintf(w, "Added %s as %q, read-only, shared with no site yet: `lendspare folders grant %s <connection>`.\n", out.Share.Path, out.Share.Name, shellWord(out.Share.Name))
		return nil
	case args[0] == "remove" && len(args) == 2:
		if err := api.post("/api/shares/remove", map[string]any{"name": args[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s is no longer shared. Its files are untouched.\n", args[1])
		return nil
	case (args[0] == "grant" || args[0] == "revoke") && len(args) == 3:
		c, err := findConnection(st, args[2])
		if err != nil {
			return err
		}
		if err := api.post("/api/shares/grant", map[string]any{"name": args[1], "connection": c.ID, "granted": args[0] == "grant"}, nil); err != nil {
			return err
		}
		if args[0] == "grant" {
			fmt.Fprintf(w, "%s: shared with %s.\n", args[1], c.Host)
		} else {
			fmt.Fprintf(w, "%s: no longer shared with %s.\n", args[1], c.Host)
		}
		return nil
	case args[0] == "again" && len(args) >= 2:
		return cliFoldersAgain(st, args[1:], api, w)
	case args[0] == "set" && len(args) >= 3:
		return cliFolderSet(st, args[1], args[2:], api, w)
	}
	return errors.New("usage: lendspare folders [add <path> [name] | remove <name> | grant|revoke <name> <connection> | again <connection> [none | <name>...] | set <name> write=on|off delete=on|off paused=on|off quota=20GB conflict=ask|newer|never programs=on|off hidden=on|off]")
}

func cliFolderSet(st *cliState, name string, pairs []string, api localCaller, w io.Writer) error {
	var sc *shareConfig
	for i := range st.Shares {
		if st.Shares[i].Config.Name == name {
			sc = &st.Shares[i].Config
		}
	}
	if sc == nil {
		return fmt.Errorf("no shared folder %q (see `lendspare folders`)", name)
	}
	for _, p := range pairs {
		k, v, _ := strings.Cut(p, "=")
		switch k {
		case "quota":
			n, err := parseSize(v)
			if err != nil {
				return err
			}
			sc.QuotaBytes = n
			continue
		case "conflict":
			if v != conflictAsk && v != conflictNewer && v != conflictNever {
				return fmt.Errorf("%s: ask, newer (a newer file replaces an older one) or never", p)
			}
			sc.OnConflict = v
			continue
		}
		if v != "on" && v != "off" {
			return fmt.Errorf("%s: on or off", p)
		}
		on := v == "on"
		switch k {
		case "write":
			sc.Writable = on
		case "delete":
			sc.AllowDelete = on
		case "programs":
			sc.AllowPrograms = on
		case "hidden":
			sc.AllowHidden = on
		case "paused":
			sc.Enabled = !on
		case "shared": // its name until 1.1
			sc.Enabled = on
		default:
			return fmt.Errorf("%s: write, delete, paused, quota, conflict, programs or hidden", k)
		}
	}
	if err := api.post("/api/shares/update", map[string]any{"name": name, "share": sc}, nil); err != nil {
		return err
	}
	fmt.Fprintf(w, "%s: saved. `lendspare folders` lists its settings.\n", name)
	return nil
}

// parseSize reads "20GB", "500 MB" or "1.5TB"; a bare number is GB, as on the settings page.
func parseSize(s string) (int64, error) {
	num, unit := strings.ToUpper(strings.ReplaceAll(s, " ", "")), int64(1<<30)
	for suffix, u := range map[string]int64{"MB": 1 << 20, "GB": 1 << 30, "TB": 1 << 40} {
		if rest, ok := strings.CutSuffix(num, suffix); ok {
			num, unit = rest, u
		}
	}
	f, err := strconv.ParseFloat(num, 64)
	if n := f * float64(unit); err == nil && n >= 1<<20 && n < 1<<60 {
		return int64(n), nil
	}
	return 0, fmt.Errorf("quota=%s: a size like 500MB, 20GB or 1.5TB", s)
}

// shellWord quotes a folder's name for a command to copy.
func shellWord(s string) string {
	if strings.ContainsAny(s, " '$&();`!#~") {
		return `"` + strings.NewReplacer("$", `\$`, "`", "\\`").Replace(s) + `"`
	}
	return s
}

func cliSites(st *cliState, args []string, api localCaller, w io.Writer) error {
	if len(args) == 2 && args[0] == "revoke" {
		if err := api.post("/api/sites/revoke", map[string]any{"key": args[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintln(w, "That site can no longer reach any folder.")
		return nil
	}
	if len(args) != 0 {
		return errors.New("usage: lendspare sites [revoke <key>]")
	}
	if len(st.Sites) == 0 {
		fmt.Fprintln(w, "No site is allowed into a folder.")
		return nil
	}
	for _, s := range st.Sites {
		var access []string
		for share, mode := range s.Shares {
			access = append(access, share+":"+mode)
		}
		fmt.Fprintf(w, "%s  %s  %s\n    key %s\n", firstNonEmpty(s.Name, "(no name)"), s.Fingerprint, strings.Join(access, " "), s.Key)
	}
	return nil
}

func printQuestions(st *cliState, w io.Writer) {
	if len(st.Questions) == 0 {
		fmt.Fprintln(w, "Nothing is waiting for you.")
		return
	}
	for _, q := range st.Questions {
		switch {
		case q.Approval != nil:
			a := q.Approval
			fmt.Fprintf(w, "%s  %s (%s) asks for %s access to %s\n    `lendspare answer %s allow|deny|later`\n", q.ID, firstNonEmpty(a.SiteName, "a site"), a.Fingerprint, a.Mode, a.Share, q.ID)
		case q.Conflict != nil:
			c := q.Conflict
			fmt.Fprintf(w, "%s  %s wants to replace %s in %s (%d bytes there, %d bytes new)\n    `lendspare answer %s replace|keep|replace-all`\n", q.ID, firstNonEmpty(c.SiteName, "a site"), c.Path, c.Share, c.ExistingSize, c.IncomingSize, q.ID)
		}
	}
}

// cliSettings prints the page's address; on a server, an SSH tunnel on the same port opens it
// from a desktop (the page answers only to 127.0.0.1:<its port>).
func cliSettings(w io.Writer) error {
	b, err := os.ReadFile(settingsURLPath())
	if err != nil {
		return errNotRunning
	}
	u := strings.TrimSpace(string(b))
	port := strings.TrimPrefix(strings.SplitN(u, "/", 4)[2], "127.0.0.1:")
	fmt.Fprintf(w, "%s\n\nFrom another computer, tunnel the same port over SSH, then open the address above there:\n    ssh -N -L %s:127.0.0.1:%s <user>@<this server>\nThe address holds a key to this page: share it with nobody.\n", u, port, port)
	return nil
}

// cliSetup checks the container engine and the card, here, without a running LendSpare. On
// Linux it prints the commands; they follow the settings page's (settings.html).
func cliSetup(args []string, w io.Writer) error {
	s := engine.Diagnose(engine.DefaultProber())
	fmt.Fprintf(w, "Docker: %s\nPodman: %s\n", toolText(s.Docker), toolText(s.Podman))
	if s.GPU == "" {
		fmt.Fprintln(w, "NVIDIA card: none seen (nvidia-smi) - jobs that need one are not taken; shared folders need none of this")
	} else {
		fmt.Fprintf(w, "NVIDIA card: %s, driver %s\n", s.GPU, firstNonEmpty(s.Driver, "?"))
	}
	fmt.Fprintf(w, "Card in containers: %s\n", s.GPUInContainers)
	if len(args) > 0 && strings.TrimLeft(args[0], "-") == "test-gpu" {
		r := testGPUInContainer()
		fmt.Fprintf(w, "\n$ %s\n%s\n", r["command"], r["output"])
		if r["ok"] != true {
			return errors.New("the container did not see the card")
		}
		fmt.Fprintln(w, "OK: a container sees the card.")
		return nil
	}
	steps := setupSteps(s)
	if len(steps) == 0 {
		if s.GPU != "" {
			fmt.Fprintln(w, "\nNothing to do. `lendspare setup --test-gpu` proves a container gets the card.")
		} else {
			fmt.Fprintln(w, "\nNothing to do.")
		}
		return nil
	}
	fmt.Fprintln(w, "\nTo do (lines starting with sudo need administrator rights; LendSpare itself does not):")
	for _, st := range steps {
		fmt.Fprintf(w, "\n%s\n", st)
	}
	return nil
}

func toolText(t engine.Tool) string {
	switch {
	case t.Answers:
		return "installed, answers"
	case t.Installed:
		return "installed, NOT answering"
	}
	return "not installed"
}

const (
	nvAPT = `curl -fsSL https://nvidia.github.io/libnvidia-container/gpgkey | sudo gpg --dearmor -o /usr/share/keyrings/nvidia-container-toolkit-keyring.gpg
curl -s -L https://nvidia.github.io/libnvidia-container/stable/deb/nvidia-container-toolkit.list | sed 's#deb https://#deb [signed-by=/usr/share/keyrings/nvidia-container-toolkit-keyring.gpg] https://#g' | sudo tee /etc/apt/sources.list.d/nvidia-container-toolkit.list
sudo apt-get update
sudo apt-get install -y nvidia-container-toolkit`
	nvDNF = `curl -s -L https://nvidia.github.io/libnvidia-container/stable/rpm/nvidia-container-toolkit.repo | sudo tee /etc/yum.repos.d/nvidia-container-toolkit.repo
sudo dnf install -y nvidia-container-toolkit`
	nvGuide = "https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html"
)

// setupSteps: the gaps in s, each a "what - commands" block. Elsewhere than Linux the settings
// page has the steps.
func setupSteps(s engine.Setup) []string {
	if s.OS != "linux" {
		if s.Engine == "" || s.GPUInContainers == "missing" {
			return []string{"Open the settings page (`lendspare --settings`): Computing, Setup lists what to run on " + s.OS + "."}
		}
		return nil
	}
	var out []string
	if s.Engine == "" {
		switch {
		case s.Docker.Installed:
			out = append(out, "Docker is installed but does not answer: start it and let your user use it, then log in again:\n    sudo systemctl enable --now docker\n    sudo usermod -aG docker $USER")
		case s.Podman.Installed:
			out = append(out, "Podman is installed but does not answer: run `podman info` to see why.")
		default:
			pm := map[string]string{"debian": "sudo apt-get update && sudo apt-get install -y podman", "fedora": "sudo dnf install -y podman", "arch": "sudo pacman -S --needed podman"}[s.Distro]
			if pm == "" {
				pm = "see https://podman.io/docs/installation"
			}
			out = append(out, "Install Podman (it then runs rootless, as you):\n    "+pm+"\nor Docker:\n    curl -fsSL https://get.docker.com | sudo sh\n    sudo usermod -aG docker $USER",
				"Then restart LendSpare.")
		}
	}
	if s.GPU == "" {
		return out
	}
	if s.GPUInContainers == "missing" {
		nv := map[string]string{"debian": nvAPT, "fedora": nvDNF, "arch": "sudo pacman -S --needed nvidia-container-toolkit"}[s.Distro]
		if nv == "" {
			nv = "see " + nvGuide
		}
		second := "Let Docker hand the card to containers:\n    sudo nvidia-ctk runtime configure --runtime=docker\n    sudo systemctl restart docker"
		if s.Engine == "podman" {
			second = "Describe the card for Podman (once; rootless containers read it):\n    sudo nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml"
		}
		out = append(out, "1. Install NVIDIA's container toolkit:\n    "+strings.ReplaceAll(nv, "\n", "\n    "), "2. "+second,
			"3. Check: lendspare setup --test-gpu")
	}
	return out
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func unit(v int, u string) string {
	if v < 0 {
		return "n/a"
	}
	return strconv.Itoa(v) + u
}

func gb(used, total int) string {
	if used < 0 || total <= 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f / %.1f GB", float64(used)/1024, float64(total)/1024)
}
