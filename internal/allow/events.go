package allow

import (
	"maps"
	"slices"
)

// eventGroups maps the only game events this program subscribes to onto the
// game's group of each: the game refuses a subscription to an event whose group
// was not asked for.
var eventGroups = map[string]string{
	"industry_job_ready": "industry",
	"server_shutdown":    "messages",
}

// Events returns the names of the permitted game events, sorted.
func Events() []string { return slices.Sorted(maps.Keys(eventGroups)) }

// EventGroups returns the groups those events belong to, sorted and unique.
func EventGroups() []string { return slices.Compact(slices.Sorted(maps.Values(eventGroups))) }

// EventAllowed reports whether name is one of the permitted events.
func EventAllowed(name string) bool { _, ok := eventGroups[name]; return ok }
