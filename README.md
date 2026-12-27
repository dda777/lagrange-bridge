# lagrange-bridge

For EVE Frontier pilots who want to watch their production on the web. You run
this program on your own computer. It reads your production through the game's
local program, `ghostprotocol`, and sends it to lagrange.social, which shows it
on <https://lagrange.social/production/process>.

By default it only reads. Started with `run --produce`, it can also start and
collect production jobs for you, see [Letting it run
production](#letting-it-run-production).

Status: early version, no binary releases yet (install from source).

## What it can do to your game

Started as `lagrange-bridge run`, it only reads. These are the three game
commands it then sends, all without arguments: `list_industry`, `list_cargo`,
`get_ship_state`. It asks for them with `--groups industry,cargo,ship,nav,api`.
Calls from the site are refused and never reach the game.

Started as `lagrange-bridge run --produce`, it can also send five commands that
change something, all of them about production: `start_job`, `collect_output`,
`stack_all`, `pause_job` and `resume_job`. Starting a job uses up materials from
your cargo. What has to hold before one of them is sent is described in [Letting
it run production](#letting-it-run-production).

The allow list compiled into the program
([internal/allow/allow.go](internal/allow/allow.go)) also permits these read
commands: `list_recipes`, `list_modules`, `list_sections`, `list_storage`,
`preview_recipe`, `available_commands`. The engine in the bridge uses
`list_recipes`. The site may ask for any of them while the bridge runs with
`--produce`.

The other ways the bridge starts `ghostprotocol`:

- `list`, to see whether a game client is running;
- `events`, subscribed to `industry_job_ready` and `server_shutdown` only, with
  `--groups industry,messages`, the two groups those events belong to
  ([internal/allow/events.go](internal/allow/events.go));
- `pair --scopes observe`, when you run `lagrange-bridge pair`
  (`observe,industry,cargo` with `--produce`);
- `control status`, `control claim --seconds 90` and `control release`, only
  with `--produce --engine local`
  ([internal/allow/control.go](internal/allow/control.go)). The bridge asks
  before each action whether the game wants a single writer. If it does, the
  bridge claims that place for one action and gives it back. If another program
  holds it, the bridge waits.

Nothing else is ever sent to the game.

## Letting it run production

The bridge can work off the goal of your planner on the site: start the jobs of
the plan, collect them when they are ready, start the next ones. This spends real
materials in the game, so four things must hold at the same time. The bridge
checks them again right before every action.

1. The game: run `lagrange-bridge pair --produce` and click Allow. It asks for
   the scopes `observe,industry,cargo`.
2. The link: run `lagrange-bridge link --produce` (add `--force` if this computer
   is linked already). It asks the site for `bridge:produce`.
3. This computer: start the bridge with `run --produce`. Without it every
   production command is refused here, whatever the site says.
4. The site: production is running on the production page.

`lagrange-bridge status` shows all four. The bridge cannot read the scopes the
game granted. It learns about a missing one when the game refuses an action, and
then stops producing until you have paired again and pressed continue on the
site.

### Where the engine runs

The engine decides what to start next. It runs in one of two places, and the
bridge has to be started for the same one the site is set to:

- `run --produce`: the engine runs on the site and sends calls to the bridge.
- `run --produce --engine local`: the engine runs in the bridge, on your
  computer. It asks the site for the plan.

If the two differ, the bridge does not produce and says so in `status` and in the
journal. Two engines for one character could start the same work twice.

`--only 700000000002` limits the bridge to one module, `--only` with several ids
separated by commas to those modules. No job is started or collected anywhere
else. `stack_all` still works on the whole cargo.

### What it does in the game

| Command | When |
| ------- | ---- |
| `start_job` | a module is free, the plan has a job for it and the input for at least one run is in the cargo |
| `collect_output` | a job the bridge started is ready |
| `stack_all` | at most every 10 minutes, to merge split stacks in your cargo |
| `pause_job`, `resume_job` | never by the engine in the bridge; the site may send them |

The engine in the bridge leaves at least 15 seconds between two actions, because
the client freezes for a moment on each. It does not touch jobs you started by
hand, nor modules you excluded on the site.

Each recipe has a budget for the current goal: 1.5 times the runs of the first
complete plan, plus one. When it is used up, the bridge starts no more of that
recipe until you press continue on the site or change the goal.

After you board another ship, the bridge waits. It produces there only once you
press continue on the site, or when the modules of the old ship are back.

### How to stop it

- Press Pause on the site. The bridge hears of it with its next snapshot, within
  about 15 seconds.
- Press Ctrl+C in the terminal, or stop the service.
- Start the bridge without `--produce`.

Jobs that are already running in the game finish. Nothing is cancelled, and the
output stays in the module until you or the bridge collect it.

The bridge also stops by itself:

- It has not reached the site for 2 minutes. The engine in the bridge then starts
  no new jobs, but still collects its own.
- Three calls of one command in a row brought no answer. That command rests for
  10 minutes.
- The planner on the site is empty. Ready jobs are still collected.
- `engine.json` cannot be read. It holds which jobs are the bridge's and what the
  budget has left. Without it the bridge would do work twice, so it does not
  produce until you delete the file yourself. Jobs started before then count as
  yours: collect them by hand.

Every stop is printed, written to the journal and shown in `status`. The feed on
the site gets it too, as soon as the site can be reached.

### What can go wrong

- When the game client hangs, a call may bring no answer although the game
  carried it out. The bridge then does not know the outcome. It does not repeat
  the call, but looks at the modules first and acts on what it finds there.
- A call of the site is on disk (`calls.jsonl`) before it goes to the game. If
  the bridge is killed at that moment, it tells the site that the outcome is
  unknown and does not run the call again.
- A pause cannot take back a call that is already on its way to the game.
- I have tested all of this against a stand-in for `ghostprotocol`, not against
  the live game. That goes for the `control` commands above all.

## What leaves your computer

A snapshot of your production holds:

- four fields about the ship: name, type name, whether it is in space, whether
  it is berthed;
- your industry modules: id, name, kind, whether they are online, and the job
  with its id, recipe, state, runs, time left, who paused it, whether you started
  it and what it makes. Other fields of the `list_industry` reply are left out
  ([internal/bridge/industry.go](internal/bridge/industry.go));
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
site asks for a fresh snapshot, says that the link was removed or, with
`--produce`, sends a call for the game.

With `--produce` more is sent:

- decisions of the engine for the feed on the site: the time, what was done or
  why not, the module id, the recipe and the number of runs;
- with `--engine local`, a request for a plan. It carries the replies to
  `list_cargo` and `list_industry` as the game gave them: every stack with its
  item id, its container, the containers with their names, and the materials of
  running jobs. The site needs the item ids to say which stacks a job should use;
- with the engine on the site, the game's replies to the calls the site sends,
  as the game gave them. Among them are the raw cargo and industry too.

`link` also sends a name for this computer (the hostname unless you pass
`--name`), the platform and the permissions it asks for.

Never sent by the bridge on its own: the ship's position, its solar system, its
ids, the local journal. Without `--produce` nothing but the totals of `list_cargo`
is sent: no item ids, no container ids or names, no volumes. The code that makes
them is [internal/bridge/cargo.go](internal/bridge/cargo.go). With `--produce` and
the engine on the site, the site may ask for `get_ship_state`, and that reply is
sent whole.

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

The production page on the site then shows your modules and jobs. To have jobs
started for you, see [Letting it run production](#letting-it-run-production).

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
  the last snapshot was sent and the last error. It also shows the four things
  that let the bridge produce, what the engine does and its last decision.
- `lagrange-bridge log [-n 50]` prints the latest lines of the journal.
- `lagrange-bridge version` prints the version (`dev` for a build from source).

The config folder is `~/.config/lagrange-bridge` on Linux and
`%AppData%\lagrange-bridge` on Windows. `LAGRANGE_BRIDGE_HOME` overrides it. In
it:

- `journal.jsonl`: every game command, refused ones included, with its
  arguments and outcome but never the reply; every start of `events` and `pair`;
  every change of state and every decision of the engine. Calls the site asked for
  carry `"source":"server"`. The `ghostprotocol list` checks are not written. At
  5 MiB the file becomes `journal.jsonl.1`, which replaces the previous one.
- `status.json`: what `status` reads.
- `engine.json`: with `--engine local`, the jobs the bridge has started and what
  it has spent of the budget.
- `calls.jsonl`: the ids and outcomes of the last calls of the site.
- `controller-id`: a random name for the `control` commands.
- `run.lock` and `refresh.lock`: keep two copies of the program from getting in
  each other's way.

## Load on the game

The bridge makes one game call at a time, whoever asks for it. Without
`--produce`, with the game open and nothing going
on, it starts `ghostprotocol` about 6 times a minute: 4 `list_industry`,
1 `list_cargo`, 1 `get_ship_state`. One long-lived `ghostprotocol events`
process runs next to them.

The site can ask for a fresh snapshot, and a change in a job triggers one too.
Cycles are never closer than 5 seconds. Under constant requests from the site
that is 12 `list_industry`, 4 `list_cargo` and 4 `get_ship_state` a minute. Job
changes can add more cargo and ship reads within the same 5 second limit.

With `--produce --engine local` the engine reads the modules every 7 seconds, and
the snapshots use that reading instead of one of their own. I counted the calls
of ten simulated minutes with two modules
(`TestLocalEngineCallBudget`), here per minute:

| | waiting for long jobs | 13 short jobs in the 10 minutes |
| - | - | - |
| `list_industry` | 9 | 11 |
| `list_cargo` | 1 | 3.5 |
| `get_ship_state` | 1 | 2.5 |
| `list_recipes` | 0 | 1.5 |
| `control status` | 0.1 | 2.5 |
| actions | 0.1 | 2.5 |
| all | 11 | 23 |

With the engine on the site, the calls it sends come on top of the bridge's own
6 a minute. The site sends one at a time.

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

The simulation of the engine runs a small part of its cases by default. All of
them take half a minute or more:

    ENGINE_SIM=full go test ./internal/engine -run TestSimulation

## License

MIT, see [LICENSE](LICENSE).
