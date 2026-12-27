# lagrange-bridge

For EVE Frontier pilots who want to watch their production on the web. You run
this program on your own computer. It reads your production through the game's
local program, `ghostprotocol`, and sends it to lagrange.social, which shows it
on <https://lagrange.social/production/process>.

Status: early version, read-only, no binary releases yet (install from source).

## What it can do to your game

It only reads. These are the three game commands this version sends, all without
arguments: `list_industry`, `list_cargo`, `get_ship_state`. It asks for them
with `--groups industry,cargo,ship,nav,api`.

The allow list compiled into the program
([internal/allow/allow.go](internal/allow/allow.go)) also permits these read
commands, which this version does not call: `list_recipes`, `list_modules`,
`list_sections`, `list_storage`, `preview_recipe`, `available_commands`.

The same file lists the production commands `start_job`, `collect_output`,
`pause_job`, `resume_job` and `stack_all`. They are compiled in and disabled.
The program refuses them unless a switch in the code is on, and nothing in this
version turns it on: no flag, no environment variable, no message from the
site. `--produce` on `pair` and `link` only asks for more permissions. Starting
jobs is planned and will need you to opt in.

The other ways the bridge starts `ghostprotocol`:

- `list`, to see whether a game client is running;
- `events`, subscribed to `industry_job_ready` and `server_shutdown` only, with
  `--groups industry,messages`, the two groups those events belong to
  ([internal/allow/events.go](internal/allow/events.go));
- `pair --scopes observe`, when you run `lagrange-bridge pair`
  (`observe,industry,cargo` with `--produce`).

Nothing else is ever sent to the game.

## What leaves your computer

A snapshot of your production holds:

- four fields about the ship: name, type name, whether it is in space, whether
  it is berthed;
- the reply to `list_industry`, unfiltered. It includes module names and ids,
  your jobs with their recipes and materials, and quantities;
- your cargo as totals per item type: type id, type name, quantity and unit.
  The bridge adds up the stacks of one type across containers;
- events: a job started, ready, collected, paused or resumed, a module went
  offline, the game opened or closed, a server shutdown. They carry at most a
  module name, a recipe name and a number of runs, or the time of the shutdown
  and the seconds left;
- the bridge version, your platform (for example `linux/amd64`), whether the
  game is running, and the times of the readings.

The cargo totals are sent when they change. In between, a snapshot only says
that the cargo is the same, with the time it was last read. The totals also go
out in the first snapshot, when the site asks for them, after a failed attempt
to send them, and at least every 10 minutes. If the site refuses a snapshot that
has them (status 400), the next ones go out without them until the totals change
or 10 minutes pass.

A snapshot goes out about every 15 seconds. While the game does not answer or
cannot be read, the last reading is sent again with the time it was made. While
the game is closed, a snapshot holds only the version, the platform, "closed"
and any events still waiting. The bridge also holds a stream open, on which the
site asks for a fresh snapshot or says that the link was removed.

`link` also sends a name for this computer (the hostname unless you pass
`--name`), the platform and the permissions it asks for.

Not sent: the ship's position, its solar system, its ids, the replies of other
game commands, the local journal. From `list_cargo` nothing but the totals is
sent: no item ids, no container ids or names, no volumes. The code that makes
them is [internal/bridge/cargo.go](internal/bridge/cargo.go). The
`list_industry` reply is not filtered, so if a game update adds a field to it,
that field is sent too.

Everything goes to `https://lagrange.social` and nowhere else. The variable
`LAGRANGE_API` points the program at another server for development. Tokens are
bound to the server that issued them and are not sent to any other.

## Install

Linux or Windows, with Go 1.26 or newer:

    go install github.com/dda777/lagrange-bridge/cmd/lagrange-bridge@latest

The binary lands in `$(go env GOPATH)/bin`. Or build from a clone:

    git clone https://github.com/dda777/lagrange-bridge
    cd lagrange-bridge
    go build ./cmd/lagrange-bridge

Then tell the program where `ghostprotocol` is, in `LAGRANGE_GP`.

### Linux (Wine or Proton)

The game's `ghostprotocol.exe` has to run in the same Wine prefix as the game.
Write a small script, for example
`~/.config/lagrange-bridge/ghostprotocol.sh`:

    #!/bin/sh
    export WINEPREFIX=/path/to/prefix
    exec /path/to/wine 'C:\…\bin64\ghostprotocol.exe' "$@"

Replace the three paths with yours, then:

    chmod +x ~/.config/lagrange-bridge/ghostprotocol.sh
    export LAGRANGE_GP="$HOME/.config/lagrange-bridge/ghostprotocol.sh"

### Windows

Set `LAGRANGE_GP` to the full path of `ghostprotocol.exe` in the `bin64` folder
of the game client. The program does not search for it. In PowerShell:

    $env:LAGRANGE_GP = 'C:\…\bin64\ghostprotocol.exe'

## First run

Start the game and log in. External programs must be allowed in the game
(Settings, GHOST PROTOCOL).

1. `lagrange-bridge pair`, then click Allow in the game window. It asks for the
   `observe` scope.
2. `lagrange-bridge link`. It asks the site for `bridge:read` and prints a code
   and the address of the `/oauth/link` page. Open it and click Connect only if
   the code there is the one in your own terminal.
3. `lagrange-bridge run`. Stop it with Ctrl+C.

The production page on the site then shows your modules and jobs.

`link --name <name>` sets the name of this computer shown on the site.
`link --force` links again when this computer is already linked. The old entry
stays on the site until you remove it in Settings, under Linked programs. An
account may have up to 5 programs.

The tokens are kept in the system keyring (service `lagrange-bridge`). Without a
working keyring they go to `token.json` in the config folder (see below), with
mode 0600. On Windows the file is protected by the permissions of your profile
folder.

## Running as a service (Linux)

[dist/lagrange-bridge.service](dist/lagrange-bridge.service) is a systemd user
unit. It expects the binary at `~/.local/bin/lagrange-bridge` and the wrapper
script at `~/.config/lagrange-bridge/ghostprotocol.sh`. From a clone:

    mkdir -p ~/.local/bin ~/.config/systemd/user
    cp "$(go env GOPATH)/bin/lagrange-bridge" ~/.local/bin/
    cp dist/lagrange-bridge.service ~/.config/systemd/user/

If you built with `go build`, copy that binary instead. Edit the `LAGRANGE_GP`
line in the copied unit if your script is elsewhere, then:

    systemctl --user daemon-reload
    systemctl --user enable --now lagrange-bridge

A user service stops when your last session ends. `loginctl enable-linger` keeps
your user services running without a session and starts them at boot.

The unit restarts the bridge after 10 seconds, except on exit codes 2 and 3:

| Code | Meaning |
| ---- | ------- |
| 0 | stopped by Ctrl+C or SIGTERM |
| 1 | any other error, including a system keyring that does not answer yet while there is no `token.json` (common right after boot) |
| 2 | not linked: never linked, removed on the site, or the tokens belong to another server. Run `lagrange-bridge link` |
| 3 | another bridge connected to your account and replaced this one |

## Looking at what it did

- `lagrange-bridge status` shows whether the site and the game are reached, when
  the last snapshot was sent and the last error.
- `lagrange-bridge log [-n 50]` prints the latest lines of the journal.
- `lagrange-bridge version` prints the version (`dev` for a build from source).

The config folder is `~/.config/lagrange-bridge` on Linux and
`%AppData%\lagrange-bridge` on Windows. `LAGRANGE_BRIDGE_HOME` overrides it. In
it:

- `journal.jsonl`: every game command, refused ones included, with its
  arguments and outcome but never the reply; every start of `events` and `pair`;
  every change of state. The `ghostprotocol list` checks are not written. At
  5 MiB the file becomes `journal.jsonl.1`, which replaces the previous one.
- `status.json`: what `status` reads.
- `run.lock` and `refresh.lock`: keep two copies of the program from getting in
  each other's way.

## Load on the game

The bridge makes one game call at a time. With the game open and nothing going
on, it starts `ghostprotocol` about 6 times a minute: 4 `list_industry`,
1 `list_cargo`, 1 `get_ship_state`. One long-lived `ghostprotocol events`
process runs next to them.

The site can ask for a fresh snapshot, and a change in a job triggers one too.
Cycles are never closer than 5 seconds. Under constant requests from the site
that is 12 `list_industry`, 4 `list_cargo` and 4 `get_ship_state` a minute. Job
changes can add more cargo and ship reads within the same 5 second limit.

While the game is closed, it runs only `ghostprotocol list`, every 15 seconds.
If the client does not answer, the bridge leaves it alone for 30, then 60, then
120 seconds. If the game needs you (not paired, a missing permission, versions
that do not match), it waits 5 minutes. A failed call is never retried within
the same cycle.

## Traffic

Snapshots over 1 KB are sent gzipped. I measured these sizes on the made-up
replies in [internal/gp/testdata](internal/gp/testdata), so read them as
approximate:

| Snapshot | JSON | Sent |
| -------- | ---- | ---- |
| cargo unchanged | 2.4 KB | 0.7 KB |
| with cargo totals | 4.6 KB | 1.2 KB |

At 4 snapshots a minute, with the cargo unchanged and sent whole every 10
minutes, that is about 4 MB of request bodies a day. HTTP headers, TLS and the
site's replies come on top. Your numbers will differ. The `list_industry` reply
is in every snapshot and grows with the number of modules and jobs.

If the site refuses a gzipped snapshot (status 415), the bridge sends it once
more uncompressed and stops compressing until you restart it.

## Unlinking and removal

1. In the site's Settings, under Linked programs, click Disconnect. A running
   bridge then deletes its tokens and exits with code 2.
2. If it was not running, delete the token yourself: the keyring entry of the
   service `lagrange-bridge`, or `token.json`.
3. Stop the service (`systemctl --user disable --now lagrange-bridge`), then
   delete the unit, the binary and the config folder.
4. Revoke the program in the game's GHOST PROTOCOL window.

## Known limits

- I have not run it next to the game on Windows. The tests pass on Windows and
  Linux in [CI](.github/workflows/ci.yml), but they use a stand-in for
  `ghostprotocol`, not the game.
- One bridge per site account at a time. A second one replaces the first, which
  exits with code 3.
- Events are delivered at least once. If the reply to a snapshot is lost, a few
  lines of the feed may appear twice.
- I checked the `ghostprotocol events` stream against the live game on
  27 December 2026. An `industry_job_ready` line is one JSON object with
  `event`, `time` (Unix seconds) and `payload`. I have not seen a live
  `server_shutdown` line yet. Lines the bridge does not understand are skipped
  and counted in the journal.
- A snapshot may be at most 1 MB as JSON and 250 KB as sent. Cargo totals that
  do not fit are left out, then an industry reply that does not fit. The totals
  hold at most 2000 item types, the ones with the largest quantity.

## Building and tests

    go build ./cmd/lagrange-bridge
    go vet ./...
    go test ./...

## License

MIT, see [LICENSE](LICENSE).
