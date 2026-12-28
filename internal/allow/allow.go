// Package allow holds every game command this program can execute.
// A command that is not listed here never reaches the game.
package allow

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Class tells what a command does and with it what has to be turned on for it.
type Class int

const (
	// Read changes nothing and needs nothing turned on.
	Read Class = iota + 1
	// Produce changes production; the pilot's --produce turns it on.
	Produce
	// Look reads what is in space around the ship, other pilots included, so it
	// needs --loot although it changes nothing. The dock is read with it: only
	// picking up depends on that.
	Look
	// Loot moves things from space into the cargo; --loot turns it on.
	Loot
)

var (
	ErrNotAllowed  = errors.New("command is not in the allow list")
	ErrProduceOff  = errors.New("production commands are turned off")
	ErrLootOff     = errors.New("pick-up commands are turned off")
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

// Pick-up commands: refused unless the pilot turned pick-up on. Turning production
// on does not do it, although the game asks for the same permission of the pairing.
var lookCommands = map[string][]string{
	"list_nearby":    {"distance", "category_ids"},
	"list_container": {"ball_id"},
	// It names the ship docked to, so the site must not ask for it either.
	"get_dock_status": nil,
}

var lootCommands = map[string][]string{
	"take": {"ball_id"},
	"loot": {"ball_id"},
}

var commandsOf = map[Class]map[string][]string{Read: readCommands, Produce: produceCommands, Look: lookCommands, Loot: lootCommands}

// Argument keys a command may not be sent without. The game fills a missing
// argument with a default: without runs, start_job refines everything the
// stacks cover, which would get around the limit on runs.
var requiredArgs = map[string][]string{
	"list_recipes":   {"module_id"},
	"list_storage":   {"ball_id"},
	"preview_recipe": {"module_id", "recipe_id"},
	"start_job":      {"module_id", "recipe_id", "runs"},
	"collect_output": {"module_id"},
	"pause_job":      {"module_id"},
	"resume_job":     {"module_id"},
	// Without them the game lists everything within 100 km, ships included.
	"list_nearby":    {"distance", "category_ids"},
	"list_container": {"ball_id"},
	"take":           {"ball_id"},
	"loot":           {"ball_id"},
}

// ClassOf returns the class of a listed command and false for any other name.
func ClassOf(command string) (Class, bool) {
	for class, commands := range commandsOf {
		if _, ok := commands[command]; ok {
			return class, true
		}
	}
	return 0, false
}

// Acts tells whether a listed command changes something in the game.
func Acts(command string) bool {
	class, _ := ClassOf(command)
	return class == Produce || class == Loot
}

// Check returns nil only if the command is listed, its class is Read or among on,
// every argument has a listed key and a well-formed value, and no required
// argument is missing.
func Check(command string, args map[string]json.RawMessage, on ...Class) error {
	class, ok := ClassOf(command)
	if !ok {
		return fmt.Errorf("%w: %q", ErrNotAllowed, command)
	}
	if class != Read && !slices.Contains(on, class) {
		off := ErrLootOff
		if class == Produce {
			off = ErrProduceOff
		}
		return fmt.Errorf("%w: %q", off, command)
	}
	keys := commandsOf[class][command]
	for key, value := range args {
		if !slices.Contains(keys, key) || !valid(key, value) {
			return fmt.Errorf("%w: %q for %q", ErrBadArgument, key, command)
		}
	}
	for _, key := range requiredArgs[command] {
		if _, ok := args[key]; !ok {
			return fmt.Errorf("%w: %q for %q is required", ErrBadArgument, key, command)
		}
	}
	return nil
}
