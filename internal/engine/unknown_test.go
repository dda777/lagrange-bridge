package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The game lists the module and says that it does not know it.
func TestUnknownModuleStorm(t *testing.T) {
	for _, command := range []string{"list_recipes", "start_job"} {
		t.Run(command, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.refuse = func(c string, _ map[string]json.RawMessage) string {
				if c == command {
					return "unknown_module"
				}
				return ""
			}
			r.run(time.Hour)
			calls := r.game.all(command)
			if len(calls) < 6 || len(calls) > 10 { // After 1, 2, 4 and 8 min, then every 10.
				t.Errorf("%d calls in an hour", len(calls))
			}
			for i := range calls[1:] {
				least := min(10*time.Minute, time.Minute<<i)
				if gap := calls[i+1].at.Sub(calls[i].at); gap < least || gap > least+time.Minute {
					t.Errorf("call %d after %v", i+2, gap)
				}
			}
			if r.planner.calls > 14 {
				t.Errorf("%d plans", r.planner.calls)
			}
			told := 0
			for _, d := range r.feed {
				if d.Kind == Replanned {
					continue
				}
				told++
				if d.Kind != Stuck || !strings.Contains(d.Text, "does not know module 1") || strings.Contains(d.Text, "no longer listed") {
					t.Errorf("%+v", d)
				}
			}
			if told < 4 || told > 7 {
				t.Errorf("told %d times: %+v", told, r.feed)
			}
			// It works again: the next trouble begins with a short pause.
			r.game.refuse = nil
			r.run(11 * time.Minute)
			if n := r.game.runs(); n < 5 {
				t.Errorf("%d runs", n)
			}
		})
	}
}

func TestOtherModulesWorkWhileOneIsUnknown(t *testing.T) {
	r := newRig(t, step7(5), on("2", 5))
	r.game.add("2")
	r.game.refuse = func(_ string, args map[string]json.RawMessage) string {
		if string(args["module_id"]) == "1" {
			return "unknown_module"
		}
		return ""
	}
	r.run(time.Minute)
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["module_id"]) != "2" {
		t.Error(c)
	}
}
