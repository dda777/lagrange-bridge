package reply

import (
	"bytes"
	"encoding/json"
	"regexp"
)

// maxCall is the most of a list_industry reply that answers a call.
const maxCall = 1 << 20

var (
	codeForm = regexp.MustCompile(`^[A-Za-z0-9_]{1,80}$`)

	cargoFields = map[string]field{"item_id": gameID, "type_id": gameID, "type_name": gameText, "quantity": gameNumber, "unit": gameText}
	// The room of a container, without its name and id: a unit is not split between two.
	roomFields = map[string]field{"capacity": gameNumber, "free": gameNumber, "dedicated": gameBool}
	// The stacks say by their ids alone which of them a recipe takes.
	stackFields  = map[string]field{"item_id": gameID}
	inputFields  = map[string]field{"name": gameText, "per_run": gameNumber, "you_have": gameNumber, "stacks": list(stackFields)}
	outputFields = map[string]field{"name": gameText, "type_id": gameID, "per_run": gameNumber}
	recipeFields = map[string]field{
		"recipe_id": gameID, "name": gameText, "max_runs": gameNumber, "runs_covered": gameNumber, "run_seconds": gameNumber,
		"outputs_per_run": list(outputFields), "inputs_per_run": list(inputFields),
	}
	startedFields = map[string]field{"job_id": gameID, "runs": gameNumber}

	// A refusal: its codes, the numbers of the game and the pilot's own job in the
	// module. The texts of the game may name anybody, so they are not among them.
	busyFields = map[string]field{
		"job_id": gameID, "recipe_id": gameID, "recipe": gameText, "state": gameCode, "runs": gameNumber,
		"seconds_left": gameNumber, "started_by_you": gameBool,
	}
	detailFields = map[string]field{
		"reason": gameCode, "game_reason": gameCode, "max_runs": gameNumber,
		"game_values": object(map[string]field{"required": gameNumber, "free": gameNumber}), "job": object(busyFields),
	}
	refusalFields = map[string]field{
		"code": codeOrNumber,
		"data": object(map[string]field{"code": gameCode, "detail": object(detailFields)}),
	}
)

func gameCode(raw json.RawMessage) (any, bool) {
	var s string
	return s, json.Unmarshal(raw, &s) == nil && codeForm.MatchString(s)
}

func codeOrNumber(raw json.RawMessage) (any, bool) {
	if code, ok := gameCode(raw); ok {
		return code, true
	}
	return gameNumber(raw)
}

func object(shape map[string]field) field {
	return func(raw json.RawMessage) (any, bool) { return known(raw, shape) }
}

func list(shape map[string]field) field {
	return func(raw json.RawMessage) (any, bool) {
		var rows []json.RawMessage
		if json.Unmarshal(raw, &rows) != nil || rows == nil {
			return nil, false
		}
		kept := []any{}
		for _, row := range rows {
			if out, ok := known(row, shape); ok {
				kept = append(kept, out)
			}
		}
		return kept, true
	}
}

// only is what shape names of raw, or an empty object.
func only(raw []byte, shape map[string]field) json.RawMessage {
	kept, ok := known(raw, shape)
	if !ok {
		return json.RawMessage(`{}`)
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return out
}

// CallIndustry answers a call for list_industry.
func CallIndustry(raw []byte) json.RawMessage {
	out, err := Industry(raw, maxCall)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return out
}

// Cargo keeps the stacks, which the planner needs one by one. The containers and
// their names are left out.
func Cargo(raw []byte) json.RawMessage {
	return only(raw, map[string]field{"items": list(cargoFields)})
}

// CallCargo answers a call for list_cargo: the stacks, and how much room each container
// has, by which the engine sees whether a finished job may fit by now.
func CallCargo(raw []byte) json.RawMessage {
	return only(raw, map[string]field{"items": list(cargoFields), "containers": list(roomFields)})
}

// Recipes keeps what the engine reads of a list_recipes reply.
func Recipes(raw []byte) json.RawMessage {
	return only(raw, map[string]field{"recipes": list(recipeFields)})
}

// Started keeps the job a start_job has made.
func Started(raw []byte) json.RawMessage { return only(raw, startedFields) }

// Nothing is for a command of which only the success counts.
func Nothing([]byte) json.RawMessage { return json.RawMessage(`{}`) }

// Refusal keeps the codes and numbers of what the game refused with.
func Refusal(raw []byte) json.RawMessage {
	out := only(raw, refusalFields)
	// The engine looks for this word wherever the game wrote it.
	const full = "DestinationFull"
	if !bytes.Contains(raw, []byte(full)) || bytes.Contains(out, []byte(full)) {
		return out
	}
	var reply map[string]any
	if json.Unmarshal(out, &reply) != nil {
		return out
	}
	data, _ := reply["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
		reply["data"] = data
	}
	detail, _ := data["detail"].(map[string]any)
	if detail == nil {
		detail = map[string]any{}
		data["detail"] = detail
	}
	detail["game_reason"] = full
	if with, err := json.Marshal(reply); err == nil {
		return with
	}
	return out
}
