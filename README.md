# LendSpare

LendSpare is a small program for Windows, macOS and Linux. It lets you offer two things from your own computer to
the services you choose: **folders** (for the websites you trust) and **spare compute** (your GPU or CPU, for
permitted tasks). It is open source (MPL-2.0): https://github.com/LendSpare/lendspare

Installing or starting LendSpare does not create an account, contact any service, or share anything.

## What it does with no connection

- Runs in the tray (Windows, macOS) or in the console, and says: **LendSpare is ready**.
- Sends nothing anywhere. It makes no network request to any service until you connect one.
- Lets you set up **shared folders** on its local settings page (`lendspare --settings`, or the tray menu). That works
  without any account; a folder is reachable by nobody until you connect a service and grant the folder to it.
- Creates this installation's identity (a random UUID and an Ed25519 key pair) on first start. It identifies the
  installation; it grants nothing.

## Connecting

You connect from the website where you use LendSpare, or from LendSpare itself. In both cases you confirm on this
computer, seeing who operates the service, its host, the service and what it asks for, before any credential exists.

- **From a website**: press *Connect this computer* there. The page offers **Open LendSpare** (a `lendspare://connect?...`
  link) or a short code. LendSpare shows the confirmation; **Allow connection** is the only action that creates a
  credential.
- **By code**: Settings page - Connect - choose the provider, type the code. Or `lendspare connect --provider <host> --code XXXX-XXXX`.
- **From LendSpare**: Settings page - Connect - choose the provider, leave the code empty; you approve on the provider's
  page. Or `lendspare connect`.

LendSpare talks only to providers on its allow-list: `lendspare.com` and `share.brainybrain.com`. A website never
names a provider's address; it can only select from that list. Development origins need `--dev-origin <origin>`.

A device can be connected to several providers at once. Each connection has its own token, scopes and switches, and
all of them are always listed. Removing or pausing one never touches another.

```
lendspare                      run (tray on a desktop, the console on a server)
lendspare connect [--provider <host>] [--code XXXX-XXXX]
lendspare connections          list connections (never prints a token)
lendspare disconnect <id>      ask the provider to end it, then delete its token
lendspare --settings           open the settings page
lendspare help                 every command
lendspare --version
```

### A server without a screen

Everything the settings page does has a command. They ask the LendSpare that is running, through the same
loopback page and its token (in the private `settings-url` file), so run them as the same user:

```
lendspare status                       computing, cards, connections, folders, firewall
lendspare compute <connection id> on   offer computing to a connection (off after connect)
lendspare pause | resume               a running job is handed back unbilled
lendspare gpus                         the NVIDIA cards; [x] = LendSpare may use it
lendspare gpus off 1                   keep card 1 for yourself (number or UUID; `all`)
lendspare limits --max-temp 80 --busy-load 30
lendspare limits --only-between 22:00-07:00   computing hours; `--only-between off` for any time
lendspare folders add /srv/backups [name]
lendspare folders grant <name> <connection id>
lendspare folders set <name> write=on delete=off
lendspare questions                    sites waiting for your approval
lendspare answer <id> allow|deny
lendspare setup [--test-gpu]           Docker/Podman and the card, with the commands to fix them
lendspare settings                     the page's address, and the SSH tunnel to open it from a desktop
```

To keep it running, a systemd user service (no root; `loginctl enable-linger` keeps it up while you are logged out):

```
mkdir -p ~/.config/systemd/user
cat > ~/.config/systemd/user/lendspare.service <<'EOF'
[Unit]
Description=LendSpare
After=network-online.target

[Service]
ExecStart=%h/.local/bin/lendspare --no-tray
Restart=on-failure

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload
systemctl --user enable --now lendspare
sudo loginctl enable-linger $USER
```

## Folders

Choose a folder on the settings page (never from a website). By default it is read-only, with a quota, and offered
to nobody. For each folder you tick the connections it is offered through. A site must be approved by you, by its
key fingerprint, before it can read; writing, deleting and replacing are separate switches. Every file operation runs
inside the folder (`os.Root`): `..`, absolute paths and links pointing out are refused. Everything a site did is in
the activity list.

When the disk holding a writable shared folder has less than 5 GB or less than 5 % free, the settings page,
`lendspare status` and `lendspare folders` say so.

While a file is being read from or written to a shared folder, LendSpare asks the system not to go to idle sleep, and
lets go about 30 seconds after the last transfer (Windows power request; macOS `caffeinate -i`; Linux
`systemd-inhibit`, where present; whether a Linux desktop's own suspend timer honours it depends on the desktop). The
screen may still switch off, and you can still put the computer to sleep. **A computer that is already asleep cannot
be reached**: LendSpare does not wake it, so set your power settings accordingly if sites must reach it at any time.

## Compute

A connection with the `compute:offer` scope can run work on this computer only when you switch computing on for that
connection (off by default). LendSpare runs **one job at a time** across all connections and asks them in turn, so two
providers cannot overcommit the GPU. While you use the GPU yourself, LendSpare steps aside. Kinds of work: ComfyUI image
workflows, local language models you already run (Ollama, LM Studio) and sandboxed containers (no host mounts but a
per-job directory, egress only through an allow-list proxy). Docker or Podman is needed for the container kinds.

The settings page (tray menu, or `lendspare --settings`) has **Pause computing**: a job that is running is handed back
at once, unpaid, to another computer. It also steps aside by itself while the card is hotter than your limit (83 °C by
default) or throttling itself, and while you use the card. **Setup for computing** on the same page checks the
container engine, the NVIDIA driver and whether containers get the card (a real test run), and for each gap shows the
commands to run and where, for your system.

On a computer with several NVIDIA cards, each has its own switch (settings page, or `lendspare gpus`). A card switched
off is never handed to a job and is not watched: playing on it does not pause LendSpare. With every card on, jobs get
all of them, as before.

**Computing hours** (settings page, or `lendspare limits --only-between 22:00-07:00`): jobs are taken only between the
two times, in this computer's local time; the hours may cross midnight. Outside them no job is taken and the status
says why. A running job finishes, and shared folders are not affected.

## Security model

- A token is issued only to the device that proved possession of its key, after you confirmed on the device.
- A connection's token goes to its own origin and nowhere else; redirects to another origin are refused.
- Secrets (the device private key, tokens) live in the OS key store where LendSpare can use it (Windows Credential
  Manager, macOS Keychain via `security`, Linux Secret Service via `secret-tool`), otherwise in a `0600` file in a
  `0700` directory. `LENDSPARE_SECRETS=file` forces the file. They never appear in config.json, logs, URLs or the console.
- The settings page listens on `127.0.0.1` only, on a random port, behind a random token; the Host header must be
  that address and changes need JSON with a matching Origin.
- A `lendspare://` link can only open the confirmation. It never changes folders, files or settings.
- Folder permissions and site keys live only on this computer; the provider cannot add a folder or let a site in.
- `lendspare disconnect`, or *Disconnect* on the page, tells the provider and deletes that token. If the provider
  revokes you, the connection shows as disconnected and only its worker stops.

## Automated testing: `--unsafe-auto-allow-sites`

**Dangerous. Do not use it on a computer with folders that matter.** `lendspare --no-tray --unsafe-auto-allow-sites`
answers "may this site reach this shared folder?" with *Allow*, without asking anybody: a site that has no access yet
and reaches a folder through one of your connections gets in, with write access where the folder is writable. A site
you gave less to keeps it, and asking for more is put to you as usual. It exists so that tests need no person at the
screen.

It is a command-line flag only: no setting, environment variable, link or website can switch it on. The tray and the
Microsoft Store app refuse it. LendSpare logs a warning at start and a line for every site it lets in, and
`lendspare status` and the settings page show that it is on. Connecting to a provider still needs your confirmation,
folders still have to be granted to a connection, an earlier *Deny* stands, and the question about replacing a file is
still asked (folders set to *Ask me*). The permissions it gives are ordinary ones: they are listed under *Sites allowed
in*, **stay after you restart without the flag**, and you remove them there or with `lendspare sites revoke <key>`.
While the flag is on, a removed site that asks again is allowed again.

## Upgrading from the mesh-daemon

On first start LendSpare copies the old program's files into its own directory and migrates them once: the old
server/token pairing becomes one connection with exactly the rights it had (`compute:offer`, `files:serve`, computing
on), and its shared folders are granted to that connection only. Originals are kept under `backup-v1/` (and the old
directory is left untouched). A migrated connection to `https://ai.artur.work` is kept but no longer served there (the marketplace moved to
lendspare.com): connect the computer to lendspare.com instead. No new connection can be
made to that origin.

## Building

```
make build                   # Go 1.25+, writes bin/lendspare
make test                    # go test ./...  (make race: with the race detector)
make lint                    # golangci-lint v2, see .golangci.yml
make dist                    # release binaries for Linux (amd64, arm64), Windows, macOS (arm64, amd64) in dist/
GO_DOCKER=1 make dist        # in golang:1.25; the macOS tray needs a Mac (cgo)
make dist-signed             # same, Windows exe signed via Azure Artifact Signing (scripts/sign-windows.sh)
SIGN_CMD="signtool ..." make dist   # or any other signing command, run before the exe is hashed
make msix                    # Microsoft Store package in dist/ (scripts/pack-msix.sh, packaging/msix)
```

Code layout: `cmd/lendspare` is the entry point, `internal/` holds the packages (see
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)). Standard library only; no third-party module. Docker:
`docker compose up -d`, then `docker compose exec lendspare /lendspare connect`.

## Environment variables

`LENDSPARE_IMAGE`, `LENDSPARE_ENGINE`, `LENDSPARE_SELF_IMAGE`, `LENDSPARE_CONFIG_DIR`, `LENDSPARE_SECRETS`. The old `MESH_IMAGE`,
`MESH_ENGINE` and `MESH_SELF_IMAGE` are still read as fallbacks and are **deprecated**. `MESH_SERVER` and
`MESH_TOKEN` (and the `--server`, `--token`, `--pair`, `--forget` flags) are gone: LendSpare has no default server and
takes no token from the environment; it prints a message saying so.

The protocol with providers is in [docs/PROTOCOL.md](docs/PROTOCOL.md); the code layout in
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).
