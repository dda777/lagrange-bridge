// Package allow holds every game command this program can execute.
// A command that is not listed here never reaches the game.
package allow

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Class tells whether a command only reads the game or changes production.
type Class int

const (
	Read Class = iota + 1
	Produce
)

var (
	ErrNotAllowed  = errors.New("command is not in the allow list")
	ErrProduceOff  = errors.New("production commands are turned off")
	ErrBadArgument = errors.New("argument is not allowed")
)

// Each entry is a command and the only argument keys it may carry.

// Read commands: they change nothing in the game.
var readCommands = map[string][]string{
	"list_industry":      nil,
	"list_cargo":         {"name"},
	"list_recipes":       {"module_id", "recipe_id", "only_runnable"},
	"list_modules":       nil,
	"list_sections":      nil,
	"list_storage":       {"ball_id"},
	"get_ship_state":     nil,
	"preview_recipe":     {"module_id", "recipe_id", "runs", "item_ids"},
	"available_commands": {"only_available"},
}

// Production commands: refused unless the pilot turned production on.
// collect_output takes no destination_id and stack_all takes no ball_id,
// so both work on the pilot's own cargo only.
var produceCommands = map[string][]string{
	"start_job":      {"module_id", "recipe_id", "runs", "item_ids"},
	"collect_output": {"module_id"},
	"pause_job":      {"module_id"},
	"resume_job":     {"module_id"},
	"stack_all":      nil,
}

// ClassOf returns the class of a listed command and false for any other name.
func ClassOf(command string) (Class, bool) {
	if _, ok := readCommands[command]; ok {
		return Read, true
	}
	if _, ok := produceCommands[command]; ok {
		return Produce, true
	}
	return 0, false
}

// Check returns nil only if the command is listed, its class is enabled and
// every argument has a listed key and a well-formed value.
func Check(command string, args map[string]json.RawMessage, produce bool) error {
	class, ok := ClassOf(command)
	if !ok {
		return fmt.Errorf("%w: %q", ErrNotAllowed, command)
	}
	keys := readCommands[command]
	if class == Produce {
		if !produce {
			return fmt.Errorf("%w: %q", ErrProduceOff, command)
		}
		keys = produceCommands[command]
	}
	for key, value := range args {
		if !slices.Contains(keys, key) || !valid(key, value) {
			return fmt.Errorf("%w: %q for %q", ErrBadArgument, key, command)
		}
	}
	return nil
}
