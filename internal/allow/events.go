package allow

import "slices"

// eventNames are the only game events this program subscribes to.
var eventNames = []string{"industry_job_ready", "server_shutdown"}

// Events returns the names of the permitted game events.
func Events() []string { return slices.Clone(eventNames) }

// EventAllowed reports whether name is one of them.
func EventAllowed(name string) bool { return slices.Contains(eventNames, name) }
