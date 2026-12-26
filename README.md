# lagrange-bridge

A small program that an EVE Frontier pilot runs on their own computer. It reads
the state of their production through the game's local program,
`ghostprotocol`, and sends it to lagrange.social. Starting production jobs is
planned for later.

Status: work in progress. There is nothing to install yet.

## Linking

1. Run `lagrange-bridge link`.
2. Open the URL it prints.
3. Confirm the code there only if it is the one you see in your own terminal.

The tokens are kept in the system keyring (service `lagrange-bridge`). Without a
working keyring they are kept in `token.json`, readable only by you, in the
`lagrange-bridge` folder of your user configuration directory
(`LAGRANGE_BRIDGE_HOME` overrides the folder).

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
