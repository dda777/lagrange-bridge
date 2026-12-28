package remote

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

// What a reply of the game could say about others. Nothing of it may reach the
// site. The names are placeholders, the ids are made up.
var others = []string{"Zz Owner", "Zz Ship", "Zz Box", "4100000000001", "4100000000002", "4100000000003"}

const foreign = `"owner_name":"Zz Owner","owner_id":4100000000001,"ship_name":"Zz Ship","berth_host_id":4100000000002,` +
	`"docked_point_id":4100000000002,"target_id":"4100000000003","character_name":"Zz Owner","pilot":"Zz Owner"`

// Each reply has what the game gives, and fields about others at every level.
var replies = map[string]string{
	"list_industry":  `{` + foreign + `,"modules":[{` + foreign + `,"module_id":7,"name":"Printer","kind":"printer","online":true,"job":{` + foreign + `,"job_id":9,"recipe":"Lens","recipe_id":1,"state":"running","runs":5,"runs_done":1,"seconds_left":12.5,"started_by_you":true,"consumed":[{` + foreign + `,"type_id":2}],"makes":[{` + foreign + `,"type_id":2,"type_name":"Lens","quantity":5}]}}]}`,
	"list_cargo":     `{` + foreign + `,"containers":[{"container_id":4100000000003,"name":"Zz Box","capacity":1,"used":0,"free":1,"dedicated":false}],"items":[{` + foreign + `,"item_id":11,"container_id":4100000000003,"type_id":2,"type_name":"Lens","quantity":5,"unit":"units","volume":1}]}`,
	"list_recipes":   `{` + foreign + `,"module_id":7,"recipes":[{` + foreign + `,"recipe_id":1,"name":"Lens","max_runs":5,"runs_covered":4,"run_seconds":10,"outputs_per_run":[{` + foreign + `,"name":"Lens","type_id":2,"per_run":1}],"inputs_per_run":[{` + foreign + `,"name":"Ore","per_run":10,"you_have":40,"stacks":[{` + foreign + `,"item_id":11,"location_id":4100000000003}]}]}]}`,
	"start_job":      `{` + foreign + `,"job_id":9,"runs":2}`,
	"collect_output": `{` + foreign + `,"collected":true,"destination":"Zz Ship","destination_id":4100000000002,"items":[{` + foreign + `,"item_id":11,"type_id":2,"quantity":5}]}`,
	"pause_job":      `{` + foreign + `,"paused":true}`,
	"resume_job":     `{` + foreign + `,"resumed":true}`,
	"stack_all":      `{` + foreign + `}`,
	"take":           `{` + foreign + `,"pending":true,"taken":[]}`,
	"loot":           `{` + foreign + `,"pending":true,"taken":[{"name":"Zz Box"}]}`,
	"list_container": `{` + foreign + `,"ball_id":"4100000000003","items":[{` + foreign + `,"item_id":4100000000003,"type_id":2,"type_name":"Lens","quantity":5,"volume":5}]}`,
}

var argsFor = map[string]string{
	"list_recipes": `{"module_id":7}`, "start_job": start, "collect_output": `{"module_id":7}`, "pause_job": `{"module_id":7}`,
	"resume_job": `{"module_id":7}`, "take": `{"ball_id":"5"}`, "loot": `{"ball_id":"5"}`, "list_container": `{"ball_id":"5"}`,
}

func replyOf(t *testing.T, command, game string) string {
	t.Helper()
	r := newRig(t, &memory{})
	r.Loot = true
	r.begin()
	r.game.reply = game
	args := argsFor[command]
	if args == "" {
		args = `{}`
	}
	r.Accept(r.event(id, command, args, 30*time.Second))
	r.work()
	got := r.sent()
	if len(got) != 1 {
		t.Fatalf("%s: %q", command, got)
	}
	return got[0]
}

func TestNoReplyNamesOthers(t *testing.T) {
	refusal := `{"code":-32000,"message":"Zz Owner took Zz Ship 4100000000002","data":{"code":"game_error",` + foreign +
		`,"detail":{` + foreign + `,"reason":"refused","job":{` + foreign + `,"job_id":9,"state":"running"},"game_values":{` + foreign + `,"free":1,"required":2}}}}`
	for command, reply := range replies {
		for _, game := range []string{reply, refusal} {
			got := replyOf(t, command, game)
			if strings.Contains(got, `"kind":"not_allowed"`) {
				t.Errorf("%s was refused: %s", command, got)
			}
			for _, secret := range others {
				if strings.Contains(got, secret) {
					t.Errorf("%s sends %q: %s", command, secret, got)
				}
			}
		}
	}
}

// A command of the allow list is either one whose reply is reduced above, or one
// the site cannot ask for.
func TestOtherCommandsAreNotForTheSite(t *testing.T) {
	closed := []string{"list_modules", "list_sections", "list_storage", "get_ship_state", "preview_recipe", "available_commands", "list_nearby", "get_dock_status"}
	args := map[string]string{"list_storage": `{"ball_id":"5"}`, "preview_recipe": `{"module_id":7,"recipe_id":1}`, "list_nearby": `{"distance":10,"category_ids":[2]}`}
	for _, command := range closed {
		if _, listed := allow.ClassOf(command); !listed || replies[command] != "" {
			t.Errorf("%s: the test is out of date", command)
		}
		r := newRig(t, &memory{})
		r.Loot = true
		r.begin()
		a := args[command]
		if a == "" {
			a = `{}`
		}
		r.Accept(r.event(id, command, a, 30*time.Second))
		r.work()
		if got := r.sent(); len(r.game.calls) != 0 || len(got) != 1 || !strings.Contains(got[0], `"kind":"not_allowed"`) {
			t.Errorf("%s: %q %q", command, r.game.calls, got)
		}
	}
	if len(replies)+len(closed) != 19 || len(siteReplies) != len(replies) {
		t.Errorf("%d reduced, %d closed, %d in the program", len(replies), len(closed), len(siteReplies))
	}
}

// The engine on the site and the page still get what they read.
func TestRepliesKeepWhatIsRead(t *testing.T) {
	for command, want := range map[string]string{
		"list_industry":  `{"modules":[{"job":{"job_id":9,"makes":[{"quantity":5,"type_id":2,"type_name":"Lens"}],"recipe":"Lens","recipe_id":1,"runs":5,"runs_done":1,"seconds_left":12.5,"started_by_you":true,"state":"running"},"kind":"printer","module_id":7,"name":"Printer","online":true}]}`,
		"list_cargo":     `{"containers":[{"capacity":1,"dedicated":false,"free":1}],"items":[{"item_id":11,"quantity":5,"type_id":2,"type_name":"Lens","unit":"units"}]}`,
		"list_recipes":   `{"recipes":[{"inputs_per_run":[{"name":"Ore","per_run":10,"stacks":[{"item_id":11}],"you_have":40}],"max_runs":5,"name":"Lens","outputs_per_run":[{"name":"Lens","per_run":1,"type_id":2}],"recipe_id":1,"run_seconds":10,"runs_covered":4}]}`,
		"start_job":      `{"job_id":9,"runs":2}`,
		"collect_output": `{}`,
	} {
		if got := replyOf(t, command, replies[command]); got != `A {"reply":`+want+`,"kind":"ok"}` {
			t.Errorf("%s: %s", command, got)
		}
	}
	for game, want := range map[string]string{
		`{"code":-32000,"data":{"code":"game_error","detail":{"reason":"too_many_runs","max_runs":4}}}`:                                                                                               `{"code":-32000,"data":{"code":"game_error","detail":{"max_runs":4,"reason":"too_many_runs"}}}`,
		`{"code":-32000,"data":{"code":"game_error","detail":{"reason":"refused","game_reason":"DigitalChemistryJobError_DestinationFull","game_values":{"free":1.5,"required":2}}}}`:                 `{"code":-32000,"data":{"code":"game_error","detail":{"game_reason":"DigitalChemistryJobError_DestinationFull","game_values":{"free":1.5,"required":2},"reason":"refused"}}}`,
		`{"code":-32000,"message":"DestinationFull","data":{"code":"game_error","detail":{"reason":"refused"}}}`:                                                                                      `{"code":-32000,"data":{"code":"game_error","detail":{"game_reason":"DestinationFull","reason":"refused"}}}`,
		`{"code":-32000,"data":{"code":"game_error","detail":{"reason":"busy","job":{"job_id":9,"recipe_id":1,"recipe":"Lens","state":"running","runs":2,"seconds_left":3,"started_by_you":false}}}}`: `{"code":-32000,"data":{"code":"game_error","detail":{"job":{"job_id":9,"recipe":"Lens","recipe_id":1,"runs":2,"seconds_left":3,"started_by_you":false,"state":"running"},"reason":"busy"}}}`,
	} {
		var sent struct {
			Reply json.RawMessage `json:"reply"`
		}
		got := replyOf(t, "start_job", game)
		if err := json.Unmarshal([]byte(got[2:]), &sent); err != nil || string(sent.Reply) != want {
			t.Errorf("%s: %s", game, got)
		}
	}
}
