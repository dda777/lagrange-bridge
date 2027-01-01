# lagrange-bridge

For EVE Frontier pilots who want to watch their production on the web. You run
this program on your own computer. It reads your production through the game's
local program, `ghostprotocol`, and sends it to lagrange.social, which shows it
on <https://lagrange.social/production/process>.

By default it only reads. Started with `run --produce`, it can also start and
collect production jobs for you, see [Letting it run
production](#letting-it-run-production). Started with `run --loot`, it shows what
lies near your ship and picks up what you click, see [Picking up from
space](#picking-up-from-space).

Status: early version. The programs are on the [latest
release](https://github.com/dda777/lagrange-bridge/releases/latest); you can also install from source.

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

Started as `lagrange-bridge run --loot`, it can send five commands for things in
space: `list_nearby`, `list_container` and `get_dock_status` read, `take` and `loot`
pick up. `--loot` and `--produce` are separate switches. Neither turns on the other's
commands.

The allow list compiled into the program
([internal/allow/allow.go](internal/allow/allow.go)) also permits these read
commands: `list_recipes`, `list_modules`, `list_sections`, `list_storage`,
`preview_recipe`, `available_commands`. The engine in the bridge uses
`list_recipes`, and so does the bridge after it, see [Load on the
game](#load-on-the-game). Of these the site may ask for `list_recipes` only, while
the bridge runs with `--produce`.

The other ways the bridge starts `ghostprotocol`:

- `list`, to see whether a game client is running;
- `events`, subscribed to `industry_job_ready` and `server_shutdown` only, with
  `--groups industry,messages`, the two groups those events belong to
  ([internal/allow/events.go](internal/allow/events.go));
- `pair --scopes observe`, when you run `lagrange-bridge pair`
  (`observe,industry,cargo` with `--produce`, `observe,cargo` with `--loot` alone);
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

### Collect to cargo

The production page has a button, Collect to cargo, on every module whose job is
ready. It also works for jobs you started by hand, which the engine leaves alone.
One click is one `collect_output` for that module.

The button needs the first three things of the list above and not the fourth: it
works while production is off or paused, wherever the engine runs, and in modules
you told the engine to leave alone. `--only` still counts. A call made by a click
can carry no other command of production, the bridge refuses it.

If your cargo has too little room, the game refuses, and the product stays in the
module. The page shows how much room it needs and how much is free, before the
click if the site can work it out and after it from the answer of the game.

### Where the engine runs

The engine decides what to start next. It runs in one of two places, and the
bridge has to be started for the same one the site is set to:

- `run --produce`: the engine runs on the site and sends calls to the bridge.
- `run --produce --engine local`: the engine runs in the bridge, on your
  computer. It asks the site for the plan.

The site is set to `local` until you choose otherwise, and a plain
`run --produce` expects the engine on the site. When the two differ, the bridge
does not produce. It prints one line that says whether to add `--engine local`
or to remove it, and `status` shows the same. Two engines for one character
could start the same work twice.

To move the engine:

1. Press Pause on the site. While production runs, the site does not let you move
   it.
2. Choose the other place on the site.
3. Restart the bridge with or without `--engine local`, then start production on
   the site again.

For 3 minutes after the move no job is started, in either place. The last start of
the old engine may still be without an answer, and by then the game shows whether
its job is there. The same happens, for a minute or two, after a call of the site
brought no answer. Jobs that are ready are still collected.

`status` then says `collecting only: no new jobs for 170 s` and why. The site names
the time that is left. The bridge counts it down by a clock that setting the time
of your computer does not change. If you restart the bridge meanwhile, it starts
nothing until the site has told it again how much is left.

### Only some modules

`--only 700000000002` limits the bridge to one module. Several ids separated by
commas limit it to those modules.

- Jobs are started, collected, paused and resumed in these modules only,
  whether the engine in the bridge or the site asks for it.
- `stack_all` is never sent. It would change the whole cargo, not only what
  these modules use. A call of the site for it is refused.
- If none of the ids is a module the game lists (a typo, or you are in another
  ship), the bridge says so in `status`, in the journal and in the terminal, and
  produces nothing.

The site hears of the list and treats the other modules like those you told it to
leave alone: it shows a lock on them, its own engine does not try them, and a job
in them does not keep production on once the queue is done. The lock ends when you
start the bridge without `--only`. A site from before this version is not told.

### What it does in the game

| Command | When |
| ------- | ---- |
| `start_job` | a module is free, the plan has a job for it and the input for at least one run is in the cargo |
| `collect_output` | a job the bridge started is ready, or you pressed Collect to cargo on the site |
| `stack_all` | at most every 10 minutes, to merge split stacks in your cargo; never with `--only` |
| `pause_job`, `resume_job` | never by the engine in the bridge; the site may send them |

A job may also refine: the queue on the site can say "refine all of this ore" or
"leave so much of it". Such a job starts with the same command and under the same
rules. If some of the ore is to stay, the bridge asks the game how much there is
right before the start and never goes below that. How much comes out depends on
the ore; the bridge does not promise it.

The engine looks at your modules, collects every job of its own that is ready, looks
again, and starts the next job in every free module the plan has work for. It sends
one command at a time and waits a second after each, because the client freezes for a
moment. Your word on the site counts before the next command, and if the game refuses
one or does not answer, the rest waits for a new look. If the game stutters, try
`--action-pause 3s`. With `--actions-per-tick 1` the engine in the bridge works as it
did before: one command, then 15 seconds of rest.

The engine does not touch jobs you started by
hand, nor modules you excluded on the site. The bridge looks at the excluded
modules once more right before each action, also when the engine on the site asks
for it.

Each recipe has a budget for the current goal: 1.5 times the runs of the first
complete plan, plus one.

### When it waits for you

Two things stop the engine until you say that it may go on:

- A budget is used up. The bridge starts no more of that recipe. The other
  recipes go on. `status` shows `budget for` and the recipe.
- You boarded another ship. The engine sees other modules than before and does
  nothing in them. `status` calls this another ship.

One more thing waits, but only in its own module: a finished job the hold has no room
for. The game refuses the collect, the feed says so once, and the bridge leaves the
output where it is. It collects the output as soon as it sees that you made room. You can
also press Collect to cargo on that module. While such a job waits, the bridge
reads the cargo once a minute. The collect itself it tries again only when there is more
room, and otherwise every 30 minutes, because the client freezes for a few seconds each
time. If that fails too, the feed says so again.

To continue, press Continue on the production page of the site. After a used up
budget, the runs of that recipe in the next plan may be started once more. In another ship, the bridge starts to produce there. A new goal in the
planner does both. When the modules of the old ship are back, the engine goes on
by itself.

The site can also pause production on its own: when the plan was changed by an
agent, from a link or from a sign-in added less than a day ago. `status` says
which. Look at the plan on the site, then press Continue.

### What it will never do

- Jettison cargo, fly, warp or jump the ship, move money or sign anything. The
  [allow list](internal/allow/allow.go) has no command for any of it, and no
  answer of the site can add one.
- Start production on the site, or press Continue for you. The bridge only reads
  what you set there.
- Take a connection from the site. The bridge opens every connection itself.

### How to stop it

- Press Pause on the site. The site asks the bridge for a snapshot right away,
  and the engine does nothing until the answer to it is here, so as a rule the
  pause holds at once. Without the event stream it takes up to the next snapshot,
  about 15 seconds. After the site has answered "too many requests" it can take
  about a minute. While the site cannot be reached, the bridge does not learn of
  the pause: it may start jobs for up to 2 minutes, and after that it only
  collects its own. With the engine on the site, the site itself stops sending
  actions.
- Press Ctrl+C in the terminal, or stop the service.
- Start the bridge without `--produce`.

Jobs that are already running in the game finish. Nothing is cancelled, and the
output stays in the module until you or the bridge collect it.

The bridge also stops by itself:

- It has not reached the site for 2 minutes. The engine in the bridge then starts
  no new jobs, but still collects its own.
- The site holds new jobs after the engine was moved, see [Where the engine
  runs](#where-the-engine-runs).
- Three calls of one command in a row brought no answer. That command rests for
  10 minutes.
- The planner on the site is empty. Ready jobs are still collected.
- Reading the link from the system keyring took more than 10 seconds, for
  example because the keyring is locked. The action of that moment is dropped
  and decided anew.
- `engine.json` cannot be read. It holds which jobs are the bridge's and what the
  budget has left. Without it the bridge would do work twice, so it does not
  produce until you delete the file yourself. Jobs started before then count as
  yours: collect them by hand. `status` and the terminal name the file; the site
  is only told that it cannot be read.
- `calls.jsonl` cannot be read. It holds which calls of the site were already
  executed, so no call of the site is executed. Delete the file, wait a minute
  (a call is good for 30 seconds) and start the bridge again.

Stops are printed, written to the journal and shown in `status`. The feed on the
site gets the ones the engine reports and the ones that need you, such as a
damaged `engine.json`, only if the link has `bridge:produce` and once the site
can be reached. A pause you pressed yourself is not a line in the feed.

### What can go wrong

- When the game client hangs, a call may bring no answer although the game
  carried it out. The bridge then does not know the outcome. It does not repeat
  the call, but looks at the modules first and acts on what it finds there.
- A call of the site is on disk (`calls.jsonl`) before it goes to the game. If
  the bridge is killed at that moment, it tells the site that the outcome is
  unknown and does not run the call again.
- A pause cannot take back a call that is already on its way to the game.
- An action of the site is given 45 seconds in the game. After that the program
  is stopped and the site is told that the outcome is unknown.
- I have tested all of this against a stand-in for `ghostprotocol`, not against
  the live game. That goes for the `control` commands above all.

## Picking up from space

The production page can show what lies near your ship: chunks of ore, wrecks and
containers, with the distance. Within 2.5 km each has a button. One click is one
`take` (ore) or one `loot` (everything in a wreck or container) in the game. For
wrecks and containers there is a second button that reads what is inside with
`list_container` and takes nothing.

To turn it on:

1. The game: `lagrange-bridge pair --loot`, then click Allow. It asks for the scopes
   `observe,cargo`.
2. The link: `lagrange-bridge link --loot` (add `--force` if this computer is linked
   already). It asks the site for `bridge:loot`.
3. This computer: `lagrange-bridge run --loot`.

If you also want production, give both flags to all three commands, for example
`lagrange-bridge run --produce --loot`. Linking again with only one of them takes
the other right away.

About the pairing you should know this: if you paired with `--produce` before, the
game already permits the bridge to take and loot, because `collect_output` and
`take` need the same `cargo` scope there. The game does not tell the two apart. What
keeps a bridge without `--loot` from picking things up is this program, its
[allow list](internal/allow/allow.go) and [gate](internal/produce/loot.go), and the
separate `bridge:loot` right of the link on the site.

### What the site gets of it

Every 30 seconds the bridge asks the game for celestials, entities and asteroids
within 10 km. Ships are a category of their own, and it does not ask for that one.
Of the reply it keeps the chunks of ore left by mining (groups named like
"Carbonaceous Regoliths"), wrecks, and the containers of the groups "Spawn
Container" and "Cargo Container" (what somebody jettisoned). Whole asteroids, debris you still have to cut, and anything already
emptied are left out.

For each object five things are sent: its id, the type id, the name of the type, the
kind and the distance rounded up to 10 m. The game also gives the owner, the
owner's name and the name of the object, and a wreck is often named after somebody's
ship. Those are dropped on your computer
([internal/nearby/nearby.go](internal/nearby/nearby.go)), and
[a test](internal/bridge/nearby_test.go) looks for them in everything that is sent.
At most 100 objects go out, and only when the list has changed.

The game refuses every pick-up while the ship is docked, also when it is docked to
another ship. `get_ship_state` does not show that, so along with the list the bridge
asks `get_dock_status` and sends one thing of it: docked or not. Which ship you are
docked to and the rest of that reply stay on your computer. If there is no answer,
nothing is sent about it. All this goes only to a site that says it takes it.

A wreck is gone from the next list if you looted it, and also if you warped away. To
tell the two apart, the bridge asks `get_ship_state` after each list and compares
where your ship is with where it was. The site gets a number that goes up when the
ship has moved more than 1.5 km or to another system. The position and the system are
not sent. This too goes only to a site that says it takes it.

Of the game's answer to a click the site gets codes and numbers: whether it went
through, whether the hold is full, whether the game is asking you something, how many
stacks arrived. From `list_container` it gets the type, quantity and volume of each
stack.

### What it will not do

- Pick anything up without your click. The engine has no way to do it, here or on
  the site.
- Take something it has not seen itself. The object has to be in the bridge's own
  latest reading, not older than 90 seconds, and within 2.5 km there.
- Answer the game. If the hold is overloaded, the game may open a window. The site
  tells you if the game says so in its answer, and you close the window in the game.
- Fly to an object, or throw anything out of the hold.

`take` answers before the harpoon has pulled the object in, so its answer does not say
whether the object fitted. Look at the next list: if the object is still there, check
the game for a message.

I have not seen the live game carry out a `loot` yet. The bridge reads that answer as
the game's own catalogue describes it. If it does not recognise
the contents of a container, the site says so.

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
- how much room the cargo has, in m³: the capacity, the used and the free room of
  all containers together (those for one kind of item only are left out), and
  the free room of the emptiest one. To a site that says it takes them it also
  sends the capacity and the free room of each of those containers (at most 32,
  the largest first), without names, ids or contents: one unit of a product
  cannot be split between containers. A site gets the sums or the list only if
  it says it takes them;
- of the recipes the engine has asked the game about, how much of your cargo the game
  takes for each input, by type: recipe id, type ids and quantities. A stack can lose the
  trait a recipe needs, and then the totals say more than you can make. Stack ids and
  names are not sent, and nothing at all to a site that does not say it takes it;
- that this version understands refining: the site gives no such work to one that
  does not say so. An older site refuses this, and gets the snapshot without it;
- events: a job started, ready, collected, paused or resumed, a module went
  offline, the game opened or closed, a server shutdown. They carry at most a
  module name, a recipe name with its number and a number of runs, or the time of the shutdown
  and the seconds left;
- the bridge version, your platform (for example `linux/amd64`), whether the
  game is running, and the times of the readings;
- with `--engine local`, how many jobs the engine collects and starts at most after one
  look at your modules (a number, 16 unless you set `--actions-per-tick`), once the site
  says it takes that;
- with `--produce --only`, the ids of those modules, once the site says it takes
  them;
- whether `--loot` is on, once the site says it takes that, and with it what lies
  near your ship, see [What the site gets of it](#what-the-site-gets-of-it).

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
`--produce` or `--loot`, sends a call for the game.

With `--produce` more is sent:

- decisions of the engine for the feed on the site: the time, what was done or
  why not, the module id, the recipe with its number and the number of runs;
- with `--engine local`, a request for a plan. It carries every stack in your
  cargo with its item id, type, quantity and unit. The site needs the item ids to say
  which stacks a job should use. Containers and their names are left out. The request
  says that this version understands refining. It also carries the module and job fields
  of `list_industry` listed above, after the engine has edited them: free modules you
  excluded or left out of `--only` are removed, busy ones among them lose their
  name, and jobs of the bridge that this reading does not show are added;
- for a call the site sends, only the fields it reads of the reply
  ([internal/reply](internal/reply)). `list_industry`: the module and job fields
  listed above. `list_cargo`: every stack with its item id, type, quantity and unit,
  and of each container its capacity and free room, without name, id or contents.
  `list_recipes`: recipes, amounts and the ids of the stacks they take. `start_job`: the job id and the runs. `collect_output`, `stack_all`,
  `pause_job` and `resume_job`: nothing but the outcome. A refusal: its codes, the
  numbers the game gave and your own job in the module, never its text. The site
  cannot ask for `get_ship_state` or any read command not named here.

`link` also sends a name for this computer (`bridge` unless you pass `--name`), the
platform and the permissions it asks for.

Folders, your user name and your hostname are not sent.
[A test](cmd/lagrange-bridge/leak_test.go) looks for them in every kind of request.

Never sent by the bridge on its own: the ship's position, its solar system, its
ids, the local journal. Without `--produce` nothing but the totals of `list_cargo`
and the room in the cargo, in all and per container, is sent: no item ids, no container ids or names, no
volumes of single stacks. The code that makes them is
[internal/bridge/cargo.go](internal/bridge/cargo.go).

Everything goes to `https://lagrange.social` and nowhere else. The variable
`LAGRANGE_API` points the program at another server for development. Tokens are
bound to the server that issued them and are not sent to any other.

## Install

The ready programs for Linux and Windows are on the [latest release](https://github.com/dda777/lagrange-bridge/releases/latest), and they need nothing else installed. How to check a download is in [Downloads and how to check
them](#downloads-and-how-to-check-them).

Or from source, with Go 1.26 or newer:

    go install github.com/dda777/lagrange-bridge/cmd/lagrange-bridge@latest

The binary lands in `$(go env GOPATH)/bin`. Or build from a clone:

    git clone https://github.com/dda777/lagrange-bridge
    cd lagrange-bridge
    go build ./cmd/lagrange-bridge

Either way, the program then has to find `ghostprotocol`. It takes the first of
these:

1. the path in `LAGRANGE_GP`;
2. the path `LAGRANGE_GP` had at an earlier `pair` or `run`, kept in the file
   `gp-path` in the config folder (see below);
3. on Linux, `ghostprotocol.sh` in the config folder;
4. `ghostprotocol` in `PATH`.

Setting `LAGRANGE_GP` once, for the first `pair`, is enough. The program does not search the
game folder. If it finds nothing, the error lists the places it looked in.

### Downloads and how to check them

A release has three files on [its page](https://github.com/dda777/lagrange-bridge/releases):
`lagrange-bridge-linux-amd64`, `lagrange-bridge-windows-amd64.exe` and `SHA256SUMS`.
Download the program for your system and `SHA256SUMS` into one folder and compare
before you run anything.

On Linux:

    sha256sum --check --ignore-missing SHA256SUMS
    chmod +x lagrange-bridge-linux-amd64

The first command has to print the name of the file with OK, or that word in the
language of your system.

On Windows, in PowerShell:

    Get-FileHash .\lagrange-bridge-windows-amd64.exe -Algorithm SHA256
    Get-Content .\SHA256SUMS

The hash has to be the one in the line with `windows` in it. PowerShell prints capital
letters and the file has small ones, that makes no difference.

If the sums differ, delete the file and download it again. If they still differ, do not
run it, and open an issue.

The sum shows that the file is the one from the release page. It does not show that
the file was made from this source. For that you can build it yourself and
compare. `go version lagrange-bridge-linux-amd64` tells which Go it was built with; with
the same one, in a clone at the tag of the release:

    VERSION=v1.2.3 scripts/build-release.sh

Put the tag of the release in place of `v1.2.3`. It writes the same three files to `build/release`, and the sums have to match.
`lagrange-bridge version` prints the version, the commit and the date of the commit.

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
of the game client. In PowerShell:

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

`link --name <name>` sets the name of this computer shown on the site. Without it
the name is `bridge`, so pass one if you link more than one computer.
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
  that let the bridge produce, whether it may pick things up, what the engine does, what the site says waits
  for you and the engine's last decision.
- `lagrange-bridge log [-n 50]` prints the latest lines of the journal.
- `lagrange-bridge version` prints the version, and for a release the commit it was
  built from with its date. A build from source says `dev`.

The config folder is `~/.config/lagrange-bridge` on Linux and
`%AppData%\lagrange-bridge` on Windows. `LAGRANGE_BRIDGE_HOME` overrides it. In
it:

- `journal.jsonl`: every game command, refused ones included, with its
  arguments and outcome but never the reply; every start of `events` and `pair`;
  every change of state and every decision of the engine. Calls the site asked for
  carry `"source":"server"`, and those you clicked there `"source":"pilot"`. The
  `ghostprotocol list` checks are not written. At 5 MiB the file becomes
  `journal.jsonl.1`, which replaces the previous one.
- `status.json`: what `status` reads.
- `gp-path`: the path `LAGRANGE_GP` had last.
- `engine.json`: with `--engine local`, the jobs the bridge has started and what
  it has spent of the budget.
- `calls.jsonl`: the ids and outcomes of the last calls of the site.
- `controller-id`: a random name for the `control` commands.
- `run.lock` and `refresh.lock`: keep two copies of the program from getting in
  each other's way.

One more lock sits outside the config folder, in `/run/user/<your id>` on Linux
(`/tmp` if there is none) and in the temporary folder on Windows. It is named
after the path of `ghostprotocol`, so two bridges for one game refuse to start even
with different config folders.

The game can forget the pairing, for example after a restart of the computer. The
bridge then tries to read the game every 30 seconds and starts, collects and
picks up nothing. `lagrange-bridge status` prints the `pair` command to run, with
the flags your bridge was started with. Run it in another terminal and click
Allow. The bridge notices by itself and reads the game again before it does
anything, so you don't have to restart it.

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
the snapshots use that reading instead of one of their own, unless the bridge has acted
in the game since: then it reads the modules once more, so that a snapshot never shows
the cargo after a start and the modules before it. I counted the calls
of ten simulated minutes in four cases (`TestLocalEngineCallBudget`), here per
minute:

| | 2 modules, long jobs | 2 modules, short jobs, recipes waiting | 12 modules, short jobs | 12 modules, nothing can start, 60 recipes waiting |
| - | - | - | - | - |
| `list_industry` | 9 | 12 | 13 | 9 |
| `list_cargo` | 1 | 3 | 3.5 | 1 |
| `get_ship_state` | 1 | 2 | 2.5 | 1 |
| `list_recipes` | 0 | 6 | 7 | 34 |
| `control status` | 0.1 | 4 | 16 | 0.1 |
| actions | 0.1 | 4 | 16 | 0.1 |
| all, on average | 11 | 30 | 57 | 45 |
| all, busiest minute | 15 | 34 | 82 | 49 |

In these cases a call takes no time. In the game it takes from half a second to
several, and the next one is sent only when the last has come back. With the times I
measured there and five busy modules it is 33 calls a minute, 7 of them actions, where
one action every 15 seconds made 23 calls and 3 actions (`TestFiveModulesWorkSideBySide`).

After one look the engine asks `list_recipes` at most 4 times, and once more after
each start, however many recipes wait, and they take turns. It collects at most one job
and starts at most one in each module, 16 actions in all, and begins none after 45 seconds.

While production is off, the bridge asks `list_recipes` again when your cargo has got
new stacks for a recipe the engine asked about in this run: once for each change, at most
8 recipes at one reading of the cargo. That is 8 calls a minute at worst, 32 if the site
asks for snapshots all the time, and none while the cargo stays as it is.

With the engine on the site, the calls it sends come on top of the bridge's own
6 a minute. The site sends one at a time.

With `--loot` two `list_nearby`, two `get_dock_status` and two `get_ship_state` a minute
are added, and one more of each after a pick-up. If one of them gets no answer, only it waits, 30, then
60, then 120 seconds. Without `list_nearby` the site shows the list as old. Production and the other readings go on.

While the game is closed, it runs only `ghostprotocol list`, every 15 seconds.
If the client does not answer, the bridge leaves it alone for 30, then 60, then
120 seconds. The client can freeze while it collects a job, and then the collect
itself gets no answer. After that the bridge waits 5 seconds, reads the modules to
see what happened, and tries once more 10 seconds later if that fails. If the game needs you (not paired, a missing permission, versions
that do not match), it asks again every 30 seconds. A failed call is never retried within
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

## The engine on the site

`cmd/lagrange-engine` is not for pilots. It is the program that runs next to the
site for those who left `--engine` at `server`: the same engine as in the bridge,
one for each pilot, whose calls the bridges execute. It speaks only to
`/bridge/engine/*` of the site's API, over plain HTTP inside a private network, and
refuses a public address.

- A call that may have reached the game counts as executed until the game shows
  otherwise. The same recipe is not started again for 170 seconds and until three
  readings in a row have shown the module free.
- The state of each pilot is on the disk before a start is sent
  (`accounts/<id>/engine.json`), so a killed engine does not start a job twice. A
  state that cannot be read stops that pilot's production, and only his.
- The API names a time in which it wants no new job: after a pilot has moved his
  engine, or while the outcome of a call is not known. Then nothing is started, and
  what is ready is still collected.
- If the API refuses the list of accounts, for example because the secrets differ,
  the log has an error line every 5 minutes. The health check stays green, as a
  restart would not help.
- On SIGTERM nothing new begins, and an action that was sent has 20 seconds to be
  answered.

To stop it for longer, remove `COMPOSE_PROFILES=engine` from `.env` first and then
stop the container. With the profile still there, the next `docker compose up -d`
for the site starts it again.

An `engine.json` from a backup does not know the jobs started since. They count as
foreign, and a start that had no answer yet may be done again. So put it back no
sooner than 3 minutes after the last start, and look in the game at what is
running. After going back to an older image, every account stands still if the
older engine does not know the version of the state, until the newer image is back.

`lagrange-engine` without arguments lists its settings. I measured 1000 made-up
accounts with short jobs and 100 KB of cargo each: 183 ticks a second, 53 MiB at
the peak. Your numbers will differ.

    ENGINE_LOAD=1 go test ./internal/fleet -run TestLoad -v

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
    go build ./cmd/lagrange-engine
    go vet ./...
    go test ./...
    scripts/build-release.sh    # what a release has, see Downloads

The simulation of the engine runs a small part of its cases by default. All of
them take half a minute or more:

    ENGINE_SIM_FULL=1 go test ./internal/engine -run TestSimulation

## License

MIT, see [LICENSE](LICENSE).
