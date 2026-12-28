package bridge

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/site"
)

func TestTheSiteHearsOfOnly(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*prodRig)
		want   []string
	}{
		"--only":             {func(r *prodRig) { r.gate.Only = []string{"700000000002", "7"} }, []string{"700000000002", "7"}},
		"every module":       {func(*prodRig) {}, nil},
		"without --produce":  {func(r *prodRig) { r.gate.Only, r.gate.Local = []string{"7"}, false }, nil},
		"an older site":      {func(r *prodRig) { r.gate.Only, r.harness.site.takesOnly = []string{"7"}, false }, nil},
		"the bridge serving": {func(r *prodRig) { r.gate.Only, r.gate.Engine = []string{"7"}, site.ModeServer }, []string{"7"}},
	} {
		r := newProdRig(t, site.ModeLocal, func(r *prodRig) { r.harness.site.takesOnly = true }, c.change)
		r.tick()
		// Not before the site has said that it takes the field.
		if s := r.site.last(t); s.Bridge.Only != nil {
			t.Errorf("%s: %q in the first snapshot", name, s.Bridge.Only)
		}
		r.wait()
		s := r.site.last(t)
		if !slices.Equal(s.Bridge.Only, c.want) {
			t.Errorf("%s: %q", name, s.Bridge.Only)
		}
		if text, _ := json.Marshal(s.Bridge); strings.Contains(string(text), "only") != (c.want != nil) {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// The site has gone back to a version that refuses the field.
func TestASiteThatRefusesOnlyGetsTheRest(t *testing.T) {
	r := newProdRig(t, site.ModeLocal, func(r *prodRig) { r.gate.Only, r.harness.site.takesOnly = []string{"7"}, true })
	r.tick()
	r.wait()
	if s := r.site.last(t); s.Bridge.Only == nil {
		t.Fatal("not sent")
	}
	r.harness.site.takesOnly = false
	r.harness.site.refuse = func(s site.Snapshot) error {
		if s.Bridge.Only != nil {
			return &site.APIError{Status: 400}
		}
		return nil
	}
	posts := r.harness.site.count()
	for range 8 {
		r.wait()
	}
	if n := r.harness.site.count() - posts; n != 7 {
		t.Errorf("%d snapshots of 8 were taken", n)
	}
}

func TestTheSiteHearsHowManyActionsATickHas(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*prodRig)
		want   int
	}{
		"the default":            {func(*prodRig) {}, 16},
		"--actions-per-tick 1":   {func(r *prodRig) { r.perTick = 1 }, 1},
		"--actions-per-tick 5":   {func(r *prodRig) { r.perTick = 5 }, 5},
		"without --produce":      {func(r *prodRig) { r.gate.Local = false }, 0},
		"the engine on the site": {func(r *prodRig) { r.gate.Engine = site.ModeServer }, 0},
		"an older site":          {func(r *prodRig) { r.harness.site.takesActions = false }, 0},
	} {
		r := newProdRig(t, site.ModeLocal, func(r *prodRig) { r.harness.site.takesActions = true }, c.change)
		r.tick()
		if s := r.site.last(t); s.Bridge.Actions != 0 {
			t.Errorf("%s: %d before the site has said that it takes it", name, s.Bridge.Actions)
		}
		r.wait()
		s := r.site.last(t)
		if text, _ := json.Marshal(s.Bridge); s.Bridge.Actions != c.want || strings.Contains(string(text), "actions") != (c.want != 0) {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// The site has gone back to a version that refuses the field: one snapshot is lost, no more.
func TestASiteThatRefusesActionsGetsTheRest(t *testing.T) {
	r := newProdRig(t, site.ModeLocal, func(r *prodRig) { r.harness.site.takesActions = true })
	r.tick()
	r.wait()
	r.harness.site.takesActions = false
	r.harness.site.refuse = func(s site.Snapshot) error {
		if s.Bridge.Actions != 0 {
			return &site.APIError{Status: 400}
		}
		return nil
	}
	posts := r.harness.site.count()
	for range 8 {
		r.wait()
	}
	if n := r.harness.site.count() - posts; n != 7 {
		t.Errorf("%d snapshots of 8 were taken", n)
	}
}

func TestTheSiteHearsThatRefiningIsUnderstood(t *testing.T) {
	r := newProdRig(t, site.ModeLocal)
	r.tick()
	if s := r.site.last(t); !s.Bridge.Refine {
		t.Error("not in the first snapshot")
	}
}

// An older site refuses the field: the same snapshot goes out without it at once, and
// the field comes back when the site says that it takes it.
func TestAnOlderSiteGetsSnapshotsWithoutRefine(t *testing.T) {
	r := newProdRig(t, site.ModeLocal)
	refused := 0
	r.harness.site.refuse = func(s site.Snapshot) error {
		if s.Bridge.Refine {
			refused++
			return &site.APIError{Status: 400}
		}
		return nil
	}
	r.tick()
	if s := r.site.last(t); s.Bridge.Refine || refused != 1 || r.harness.site.count() != 1 {
		t.Fatalf("%+v after %d refusals", s.Bridge, refused)
	}
	for range 5 {
		r.wait()
	}
	if refused != 1 || r.harness.site.count() != 6 {
		t.Errorf("%d refused, %d taken", refused, r.harness.site.count())
	}
	r.harness.site.refuse, r.harness.site.takesRefine = nil, true
	r.wait()
	r.wait()
	if !r.site.last(t).Bridge.Refine {
		t.Error("the site was updated and does not hear of it")
	}
}

// The site finds the goal done and switches production off: the engine, which has not
// heard of it yet, is refused a plan. That is a normal end.
func TestSwitchedOffByTheSiteIsNoFailure(t *testing.T) {
	r := newProdRig(t, site.ModeLocal)
	r.pass(60 * second)
	plans := func() int { r.site.mu.Lock(); defer r.site.mu.Unlock(); return r.site.plans }
	before := plans()
	if before == 0 {
		t.Fatal("no plan")
	}
	r.site.mu.Lock()
	r.site.planErr = &site.APIError{Status: 409, Code: "not_running"}
	r.site.plan = ""
	r.site.mu.Unlock()
	r.pass(6 * 60 * second)
	if n := plans() - before; n == 0 {
		t.Fatal("no plan was asked for")
	}
	r.site.set(func(p *site.Production) { p.State = "idle" })
	r.pass(60 * second)
	before = plans()
	r.pass(6 * 60 * second)
	if plans() != before {
		t.Error("the engine goes on asking")
	}
	if slices.Contains(r.site.kinds(), engine.Errors) {
		t.Errorf("%q", r.site.kinds())
	}
}
