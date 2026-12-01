# Architecture

One Go module (`github.com/LendSpare/lendspare`), standard library only.

## Layout

| Path | Contents |
|---|---|
| `cmd/lendspare` | `main`: calls `app.Main` |
| `internal/app` | the program: daemon, connections, pairing, shared folders, compute kinds, settings page, tray |
| `internal/secrets` | key stores: OS store (Credential Manager, Keychain, Secret Service) layered over a private file |
| `internal/engine` | the container CLI (docker or podman), GPU probes |
| `internal/egress` | the allow-list proxy for pipeline containers |
| `internal/proc` | starts helper programs without a console window |
| `scripts/build.sh` | release binaries with checksums (`make dist`) |

## Files in `internal/app`

| Area | Files |
|---|---|
| Entry, flags, compute loop | `main.go` (`Main`, flags, `daemon`, `step`, capability reports), `scheduler.go`, `cli.go` (`connect`, `connections`, `disconnect`), `app.go` (`app`, link hand-off) |
| Identity and config | `config.go` (schema 2, device key, v1 migration); secrets in `internal/secrets` |
| Connections | `connections.go` (`manager`: add/update/remove/pause, one `apiClient` per (connection, origin)), `origins.go` (allow-list), `api.go` (bearer client, same-origin redirects) |
| Pairing | `connect.go` (provider description, intent / code / device-code flows, confirmation text, deep-link parsing) |
| Front ends | `settings.go`, `settings_connections.go`, `settings_compute.go` (pause, limits, setup checks, GPU test), `settings.html` (loopback page), `tray_windows.go`, `tray_darwin.go|.m|.h`, `tray_menu.go` (shared by both trays), `dialog_*.go`, `autostart_*.go`, `link_*.go` (lendspare:// registration) |
| Shared folders | `files_*.go` (store and grants, sealed protocol, relay, direct, mailbox, quota, activity), `diskspace*.go` (low-disk warning), `keepawake*.go` (no idle sleep during a transfer), `unsafe_allow.go` (test-only auto-allow) |
| Compute | `comfy*.go`, `llm.go`, `container.go`, `curated_image.go`, `schedule.go` (computing hours), `guard.go` + `guard_daemon.go` (heat, the owner's own use, handing a job back); engine, GPU samples (`engine/sample.go`), setup checks (`engine/setup.go`) and egress proxy in `internal/` |

## One device, many connections

`manager` owns `config.json`. A `connection` is (provider origin, account label, service, scopes, token) plus local
switches: `paused` (stops that connection's workers), `compute` (the local computing switch, off for new connections)
and, in `files.json`, which folders are granted to it. The manager reloads the file when it changes on disk, so the
command line and a running tray agree.

Eligibility is computed, never stored:

- compute worker: `state=connected` and origin allowed and not paused and `compute` and scope `compute:offer`;
- files: `state=connected` and origin allowed and not paused and scope `files:serve`, and per folder: granted to it.

`reportAll` sends each connection only what it may know: compute facts with scope and switch, folder names for folders
granted to it. A connection with nothing to be told gets no request.

## The compute scheduler

There is one compute loop (`daemon.step`). Each pass gates on the GPU once (foreign use, free VRAM, container engine),
then asks the eligible connections for a job in round-robin order (`scheduler.order`: the one after the last served
goes first), runs the first job it gets **to its end**, and returns. So at most one compute job runs at a time across
all connections, and a busy connection cannot starve another. `d.api` is the client of the connection whose work is
running; it is written only by this loop. A 401/403 on a claim, report or files poll marks only that connection
disconnected (token deleted, record kept). File sessions are served concurrently (up to four) by a separate poller that
walks the files-eligible connections.

The owner's computing hours (`computeLimits.From`/`Until`, "HH:MM" local, may cross midnight) are checked in `step`
before anything is probed or claimed, and an owned ComfyUI is stopped outside them. They are not part of `yieldFor`: a
running job finishes. They are saved by their own call (`/api/compute/hours`), so saving the other limits keeps them.

### Stepping aside: pause, the owner's own use, heat

`gpuGuard` (`guard.go`) turns nvidia-smi samples into two answers, and holds no probes, so every rule is tested
without a card:

- **Too hot.** At the owner's limit (default 83 °C) or while the card throttles itself for heat or power (clocks event
  reasons 0x08, 0x20, 0x40, 0x80; the software power cap 0x04 is a card at its normal limit), the loop takes no GPU
  work; it takes it again 8 °C below the limit. A running job finishes, unless the card is 7 °C past the limit or in
  hardware thermal slowdown or power brake: then it is handed back.
- **The owner is using the card.** Between jobs, once nothing of ours ran for 20 s, load above the owner's threshold
  (default 30 %) on two samples is theirs - a game shows up here on every system. During a job the load is ours, so
  the owner shows up only as memory: a compute program outside our containers (native Linux, where `docker top` PIDs
  are host PIDs), or the card's memory rising 800 MB past the level our job settled at in its first 45 s. Windows
  (WDDM) reports no per-process memory and Docker Desktop's or podman's VM hides the PIDs, so there it is the memory
  rise alone.

A job is handed back from `waitContainer` (checked every second, the card every 5 s) when the person pauses
everything (tray or settings page), pauses its connection or switches its computing off, or for the two reasons
above: the container is killed and `submit` carries `yield` (`owner_paused`, `owner_busy`, `gpu_hot`). The server
re-queues the job without counting the attempt, and nobody is charged. LLM and ComfyUI jobs are short and run to
their end; a pause takes effect before the next one. The limits are saved in `config.json` (`compute`).

### Which graphics cards; the command line

`engine.ReadCards` reads every NVIDIA card in one nvidia-smi query (index, UUID, load, memory, temperature, name last
since it may hold a comma) and the throttle bitmask per index. The owner's choice is kept as the cards switched off,
by UUID (`computeLimits.OffGPUs`), so a card added later is offered like the others and an empty list means "all".
`gpuChoice()` turns it into the UUIDs for `engine.GPUArgs` (`--gpus all` while nothing is off, `--gpus device=<uuid>`
or `"device=<a>,<b>"`, Podman's CDI `nvidia.com/gpu=<uuid>`) and for `GPUState`, which then counts foreign memory
(`gpu_uuid`) and free memory only on those cards. The guard sees `engine.Combine` of the chosen cards: the hottest,
the busiest, memory summed; a card switched off is neither used nor watched. Switching off a card a job runs on hands
the job back (`yieldPaused`); ComfyUI restarts on the cards left. Providers are told the chosen cards' names.

The commands besides connect/connections/disconnect (`cli_local.go`) are a client of the running instance's settings
API: the URL and token from the `0600` `settings-url` file, the same path `handOffLink` uses. They can do what the
page can and nothing more; `setup` alone runs without an instance (`engine.Diagnose`, and on Linux the commands the
page would show). `lendspare settings` prints the SSH tunnel that opens the page from a desktop: the page answers only
to `127.0.0.1:<its port>`, so the tunnel keeps the port.

### A firewall that blocks the program; the tray icon

Every client to a provider or a mailbox goes through `firewallTransport` (`firewall.go`). A dial the system refuses
(WSAEACCES 10013 on Windows, EACCES or EPERM elsewhere - a firewall or antivirus, not a server that is down) is tried
again after 1, 2, 4, 8 and 16 seconds, re-sending a body from `GetBody`; still refused, the host is recorded, the
person gets one desktop notice, the status line turns red and the settings page shows what to allow (the program's
path, and for the Windows firewall the `New-NetFirewallRule` line). Requests go on, and the first that gets through
clears it. Tests shorten the schedule to milliseconds (`TestMain`).

The tray icon is the logo (`trayicon.png`, the brand art at 32x32) with its "S" in the state's colour
(`trayicon.go`): green working or waiting for jobs, yellow paused, stepped aside or waiting for the person, red when
it cannot work. Windows hides new tray icons; `trayIconVisible()` reads `HKCU\Control Panel\NotifyIconSettings`
(`IsPromoted`) and the settings page asks the person to show it while it is hidden. A program may not promote itself.

## Shared folders: sleep, disk space, unattended tests

`serve` holds `keepAwake` around `read` and `write`, so relay, mailbox and direct transfers are all covered (including
a write that waits for the person's answer about replacing a file). Holds are counted; the system is asked once and
released `keepAwakeLinger` after the last one. Windows sets `ES_CONTINUOUS|ES_SYSTEM_REQUIRED` from one locked thread;
macOS runs `caffeinate -i -w <pid>`; Linux runs `systemd-inhibit --what=idle ... cat`, which ends when our end of the
pipe closes.

`lowDisk` adds `lowDisk` to a share in `/api/state` only (never to capability reports), for enabled, writable, readable
shares whose disk has under 5 GB or 5 % free for this user.

`--unsafe-auto-allow-sites` acts at one point, in `authorise` after the Deny check, and only for a site with no access
to the folder yet: it stores an ordinary grant (write where the folder is writable) and logs it. The switch lives in the process (`config`, `filesService`), is refused for the packaged app and the tray, and
nothing saves it or sets it over the settings API. `askConflict` and pairing do not look at it. A settings-page
*Restart* runs the same command line again, the flag included.

## Secrets

`secrets.Store` has Get/Set/Delete by name (`device-key`, `token-<connection id>`). The OS store is one per user
account, not per config directory: a config without a device adopts a `device-key` already there and never
replaces it (another config, the installed app, may depend on it). Tests and side-by-side runs use
`LENDSPARE_SECRETS=file`. `secrets.Open` returns a
`secrets.Layered`: the OS store when present, falling back to `secrets.json` (0600 in the 0700 config directory) if the
store is missing or refuses a write. Windows uses Credential Manager through advapi32 syscalls; macOS the `security`
tool (`-i`, secret on stdin, hex-encoded); Linux `secret-tool` when a session bus exists. The fallback is what tests use.
`files.key` (the shared-folder seal key) stays a private file beside the config, outside any folder that can be shared.

## Migration

`loadConfig` runs before anything reads `files.json`. If `config.json` is absent but the previous program's directory
exists, the known files are copied (not moved) into the new directory. A schema-1 `config.json` is backed up to
`backup-v1/`, becomes one connection (same scopes, computing as it was, legacy flag for `https://ai.artur.work`), and
`files.json` is stamped schema 2 with each folder granted to that connection only (also backed up). The stamp makes the
step idempotent. A migrated origin that is not allowed (a development address) is kept but does not run until
`--dev-origin` names it.

## Deep link and loopback server

`lendspare://connect?origin=<host>&intent=<nonce>` is parsed strictly (exactly those two parameters). Windows registers it
under HKCU, Linux through a `.desktop` file; macOS needs an app bundle and does not register it yet. The second process
posts the link to the running instance's loopback server with the token from the private `settings-url` file and exits;
if none runs, LendSpare starts and confirms the link once up. The handler creates a pending confirmation and nothing else.
