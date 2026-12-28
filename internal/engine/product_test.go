package engine

import (
	"strings"
	"testing"
	"time"
)

// Of recipe 7 the game says R7, and it makes a Lens.
func TestDecisionsNameTheProduct(t *testing.T) {
	step := step7(5)
	step.Name = "Lens"
	r := newRig(t, step)
	r.tick()
	r.produce(time.Hour)
	for _, kind := range []string{Started, Collected, BudgetSpent, WaitingPilot} {
		for _, d := range r.kinds(kind) {
			// The site finds a stop by the name of the recipe: that stays.
			if d.Product != "Lens" || d.Recipe != "R7" || strings.Contains(d.Text, "R7") {
				t.Errorf("%+v", d)
			}
		}
		if len(r.kinds(kind)) == 0 {
			t.Errorf("no %s", kind)
		}
	}
	if d := r.kinds(BudgetSpent)[0]; !strings.Contains(d.Text, "Lens") {
		t.Errorf("%+v", d)
	}
}

// A job from before the program was started, with no plan that has its recipe.
func TestTheProductIsReadFromTheJob(t *testing.T) {
	r := newRig(t)
	r.game.module("1").job = strings.Replace(job("50", "7", "running", 5, true), `}`, `,"makes":[{"type_id":5,"type_name":"Lens","quantity":5}]}`, 1)
	r.tick()
	if d := r.wantKind(ForeignJob, 1)[0]; d.Product != "Lens" || d.Recipe != "R7" {
		t.Errorf("%+v", d)
	}
}
