# lagrange-bridge

A small program that an EVE Frontier pilot runs on their own computer. It reads
the state of their production through the game's local program,
`ghostprotocol`, and sends it to lagrange.social. Starting production jobs is
planned for later.

Status: work in progress. There is nothing to install yet.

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

## License

MIT, see [LICENSE](LICENSE).
