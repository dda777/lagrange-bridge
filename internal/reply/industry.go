// Package reply reduces what the game answers to the fields that may leave the
// computer. Everything it does not name is left out.
package reply

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
)

const (
	maxModules = 200
	maxMakes   = 64
	// maxText is for a name or another text of the game.
	maxText = 64
	// maxWhole is the largest whole number the site can hold exactly.
	maxWhole = 1<<53 - 1
)

// field gives what is sent of a value, and false for one of the wrong kind: the
// site would refuse the whole snapshot for it.
type field func(json.RawMessage) (any, bool)

var (
	makesFields = map[string]field{"type_id": gameID, "type_name": gameText, "quantity": gameNumber}
	jobFields   = map[string]field{
		"job_id": gameID, "recipe": gameText, "recipe_id": gameID, "state": gameText, "runs": gameNumber, "runs_done": gameNumber,
		"runs_produced": gameNumber, "seconds_left": gameNumber, "started_by_you": gameBool, "paused_by": gameText, "makes": gameMakes,
	}
	moduleFields = map[string]field{
		"module_id": gameID, "name": gameText, "kind": gameText, "online": gameBool,
		"job": func(raw json.RawMessage) (any, bool) { return known(raw, jobFields) },
	}

	errNotIndustry = errors.New("the list_industry reply has no list of modules")
	idDigits       = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// Industry turns a list_industry reply into {"modules":[...]} with the known
// fields only and without empty ones, but for the job of a free module, which is
// null. Modules that do not fit in limit bytes are left out.
func Industry(raw []byte, limit int) ([]byte, error) {
	var reply struct {
		Modules *[]json.RawMessage `json:"modules"`
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Modules == nil {
		return nil, errNotIndustry
	}
	modules := []any{}
	for _, entry := range *reply.Modules {
		module, ok := known(entry, moduleFields)
		if !ok || module["module_id"] == nil || len(modules) == maxModules {
			continue
		}
		if module["job"] == nil {
			module["job"] = nil
		}
		modules = append(modules, module)
	}
	for {
		out, err := json.Marshal(map[string]any{"modules": modules})
		if err != nil || len(out) <= limit {
			return out, err
		}
		modules = modules[:len(modules)*3/4]
	}
}

// known keeps the fields of an object that are in shape and of the right kind.
func known(raw json.RawMessage, shape map[string]field) (map[string]any, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil, false
	}
	kept := map[string]any{}
	for key, value := range object {
		if keep := shape[key]; keep != nil && string(value) != "null" {
			if out, ok := keep(value); ok {
				kept[key] = out
			}
		}
	}
	return kept, true
}

func gameText(raw json.RawMessage) (any, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	return truncate(s, maxText), true
}

func gameBool(raw json.RawMessage) (any, bool) {
	return raw, string(raw) == "true" || string(raw) == "false"
}

func gameNumber(raw json.RawMessage) (any, bool) {
	n, err := strconv.ParseFloat(string(raw), 64)
	return raw, err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
}

// gameID gives an id as a number, or as a string if a number would lose digits
// on the site.
func gameID(raw json.RawMessage) (any, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, idDigits.MatchString(s)
	}
	if !idDigits.Match(raw) {
		return nil, false
	}
	if n, err := strconv.ParseUint(string(raw), 10, 64); err != nil || n > maxWhole {
		return string(raw), true
	}
	return raw, true
}

func gameMakes(raw json.RawMessage) (any, bool) {
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil {
		return nil, false
	}
	kept := []any{}
	for _, row := range rows[:min(len(rows), maxMakes)] {
		if made, ok := known(row, makesFields); ok {
			kept = append(kept, made)
		}
	}
	return kept, true
}

// truncate cuts s to at most limit characters.
func truncate(s string, limit int) string {
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}
