# lagrange-bridge

A small program that an EVE Frontier pilot runs on their own computer. It reads
the state of their production through the game's local program,
`ghostprotocol`, and sends it to lagrange.social. It only reads; starting
production jobs is planned for later.

Status: work in progress. There is no release yet.

## Running

`LAGRANGE_GP` must hold the full path of `ghostprotocol` (on Linux, of the
script that starts it through Wine).

1. `lagrange-bridge pair`, then click Allow in the game window.
2. `lagrange-bridge link` (below).
3. `lagrange-bridge run`.

`lagrange-bridge status` says whether the site and the game are reached and when
the last snapshot was sent. `lagrange-bridge log [-n 50]` prints the latest
lines of the journal.

## Linking

1. Run `lagrange-bridge link`.
2. Open the URL it prints (the site's `/oauth/link` page).
3. Confirm the code there only if it is the one you see in your own terminal.

The bridge is named after this computer's hostname. The name is sent to the
site, stored there and shown to you; `--name` sets another one.

Linked programs are managed in the site's Settings; an account may have up to
5. `lagrange-bridge link --force` links again. The old entry stays on the site
until you remove it there.

The tokens are kept in the system keyring (service `lagrange-bridge`). Without a
working keyring they are kept in `token.json` in the `lagrange-bridge` folder of
your user configuration directory (`LAGRANGE_BRIDGE_HOME` overrides the
folder). The file has mode 0600; on Windows it is protected by the permissions
of your profile folder.

## Commands the bridge may execute

The list is compiled into the program
([internal/allow/allow.go](internal/allow/allow.go)). A request for any other
command, or with an argument outside the list, is refused before
`ghostprotocol` is started.

Read (always allowed):

- `list_industry`
- `list_cargo`
- `list_recipes`
- `list_modules`
- `list_sections`
- `list_storage`
- `get_ship_state`
- `preview_recipe`
- `available_commands`

Production (refused unless the pilot turns production on):

- `start_job`
- `collect_output`
- `pause_job`
- `resume_job`
- `stack_all`

Apart from these, the bridge runs `ghostprotocol list` to see whether a game
client is running.

With `run` it also keeps `ghostprotocol events --events
industry_job_ready,server_shutdown` open while the game is running; no other
event is subscribed to. `pair` runs `ghostprotocol pair --scopes observe`
(`--produce`: `observe,industry,cargo`).

## What is sent to the site

About every 15 s (slower if the site asks), at most once per 5 s:

- the version of the bridge and the platform, and whether the game is running;
- the game's replies to `list_industry` and `list_cargo` as they are (the
  cargo is read once a minute, after a job changes and when the site asks (at
  most every 15 s), and is left out if it is
  too large);
- of the ship only four fields: name, type name, whether it is in space and
  whether it is berthed;
- events: a job started, ready, collected, paused or resumed, a module went
  offline, the game opened or closed, a server shutdown. They carry at most the
  module name, the recipe name and the number of runs, or the time of the
  shutdown.

The position of the ship, the solar system and the ids of the ship never leave
the computer. While the game does not answer or cannot be read, the last reading
is sent again every 15 s with the time it was made at, and the game is not
called more often for it. While the game is closed, only the version, platform,
"closed" and queued events are sent.

Events are delivered at least once: if the reply to a snapshot is lost, a few
lines of the feed may appear twice.

The bridge also holds a stream open on which the site asks for a fresh snapshot
or tells that the link was removed.

## Files

In the same folder as `token.json`:

- `journal.jsonl`: every game call (command, arguments, outcome, never the
  reply) and every change of state. At 5 MiB it becomes `journal.jsonl.1`,
  replacing the previous one.
- `status.json`: the current state, read by `status`.
- `run.lock`: keeps a second `run` from starting.

## Exit codes

- `0`: stopped by an interrupt or SIGTERM.
- `1`: another error, including a system keyring that does not answer while there
  is no `token.json` (right after boot it may not be up yet).
- `2`: there is no usable link; run `lagrange-bridge link` again.
- `3`: another bridge connected to the account. Only one may run.

## systemd

[dist/lagrange-bridge.service](dist/lagrange-bridge.service) is a user unit. Put
the binary in `~/.local/bin`, set `LAGRANGE_GP` in the unit, then:

    cp dist/lagrange-bridge.service ~/.config/systemd/user/
    systemctl --user daemon-reload
    systemctl --user enable --now lagrange-bridge

It restarts the bridge except after the exit codes 2 and 3.

## License

MIT, see [LICENSE](LICENSE).
