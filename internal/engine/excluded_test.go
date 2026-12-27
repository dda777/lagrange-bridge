package engine

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExcludedJobIsStillPlannedFor(t *testing.T) {
	r := newRig(t)
	r.game.add("2")
	r.game.add("3")
	r.planner.ask = func(industry json.RawMessage) Plan {
		runs, free := jobsIn(industry)
		if runs >= 5 || len(free) == 0 {
			return Plan{}
		}
		return Plan{Steps: []Step{{ModuleID: free[len(free)-1], RecipeID: "7", Runs: 5 - runs}}}
	}
	r.tick()
	r.wantCalls("start_job", 1)
	r.control.Excluded = map[string]bool{"3": true, "2": true}
	r.run(TReplan + 3*Tick)
	r.wantCalls("start_job", 1)
	if s := string(r.planner.industry); !strings.Contains(s, `"module_id":3`) || !strings.Contains(s, `"name":""`) || strings.Contains(s, `"module_id":2`) {
		t.Error(s)
	}
	if r.clean {
		t.Error("the plan counts on a job")
	}
}

func TestNotDoneWhileABlockedPlanIsEmpty(t *testing.T) {
	plan, err := ParsePlan(json.RawMessage(`{"summary":"No job can be started yet.","printOrder":[],"remaining":[],"missing":{},"blocked":[{"items":["Frame"],"needsProducer":"Assembler"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.planner.plan = plan
	if r.tick() {
		t.Error("done")
	}
}

func TestExcludedModuleTakesNoTurn(t *testing.T) {
	r := newRig(t, step7(5), Step{ModuleID: "2", RecipeID: "7", Runs: 5})
	r.game.add("2")
	r.control.Excluded = map[string]bool{"1": true}
	r.tick()
	if c := r.wantCalls("start_job", 1)[0]; string(c.args["module_id"]) != "2" {
		t.Error(c)
	}
}
