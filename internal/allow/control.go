package allow

import "slices"

// control holds the only `ghostprotocol control` subcommands this program runs,
// with all of their arguments. They ask who may act in the game, take that place
// for one action and give it back. The claim ends by itself if this program dies;
// it outlasts the longest call.
var control = map[string][]string{
	"status":  {"control", "status"},
	"claim":   {"control", "claim", "--seconds", "90"},
	"release": {"control", "release"},
}

// Control returns the arguments of a listed subcommand and false for any other.
func Control(subcommand string) ([]string, bool) {
	args, ok := control[subcommand]
	return slices.Clone(args), ok
}
