package bridge

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/produce"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock/clocktest"
)

// moveEngine has the pilot move the engine on the site, which holds the starts
// for three minutes, and starts the bridge anew for the new place.
func (r *prodRig) moveEngine(mode string) {
	r.site.set(func(p *site.Production) { p.Mode = mode })
	r.site.holdTo = r.clock.Now().Add(3 * time.Minute)
	r.restart(mode)
}

// restart is a new run of the program: nothing of the old gate is left.
func (r *prodRig) restart(mode string) {
	r.gate = &produce.Gate{Local: true, Engine: mode, Clock: r.clock, Scope: r.gate.Scope}
	r.loop.nextTick = time.Time{}
	r.connect()
}

const printB = `{"printOrder":[{"module":"P #700000000003","item":"A","recipeId":%RECIPE,"runs":2}],"goal":"1700000000000"}`

func planB(recipe string) string { return strings.ReplaceAll(printB, "%RECIPE", recipe) }

// A start the site asked for has no answer, and its job does not show yet. The
// pilot moves the engine into the bridge. The plan still names that work, and
// another module is free: only the hold keeps it from being started again.
func TestMovedHereWithALostStart(t *testing.T) {
	r := newProdRig(t, "server")
	r.factory.lose = "start_job"
	r.factory.shows = r.clock.Now().Add(100 * second)
	stop, _ := r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	r.call(c, callOne, "start_job", startOne, r.clock.Now())
	if got := r.results(1); got[0] != `pipe {}` {
		t.Fatalf("%q", got)
	}
	stop()
	r.factory.lose = ""
	r.site.plan = planB("66")
	r.moveEngine("local")
	r.pass(40 * second)
	r.loop.writeStatus(true)
	if p := r.status().Production; !strings.HasPrefix(p.Engine, "collecting only: no new jobs for ") || !strings.Contains(p.Engine, " s: ") {
		t.Errorf("%+v", p)
	}
	// A restart in the middle of the hold does not end it.
	r.restart("local")
	r.pass(2 * time.Minute)
	if n := r.factory.count("start_job"); n != 1 {
		t.Fatalf("%d starts while the site holds them: %q", n, r.factory.calls)
	}
	if n := strings.Count(r.log.String(), "no new jobs for "); n != 2 { // Once in each run.
		t.Errorf("told %d times: %s", n, r.log.String())
	}
	r.site.plan = planB("67") // The job is seen now, so the site plans the rest.
	r.pass(time.Minute)
	if n := r.factory.count("start_job"); n != 2 {
		t.Errorf("%d starts after the hold: %q", n, r.factory.calls)
	}
}

// The other way: the bridge's own start has no answer, and the engine moves to
// the site. The bridge refuses a start of the site for as long, not a collect.
func TestMovedToTheSiteWithALostStart(t *testing.T) {
	r := newProdRig(t, "local")
	r.factory.lose = "start_job"
	r.site.plan = planB("66")
	for r.factory.count("start_job") == 0 {
		r.pass(second)
	}
	r.factory.lose = ""
	r.moveEngine("server")
	r.clock.advance(postGap)
	posted := r.harness.site.count()
	r.start()
	c := r.conn()
	r.hello(c)
	r.posted(posted + 1)
	r.call(c, callOne, "start_job", startOne, r.clock.Now())
	r.call(c, "BBBBBBBBBBBBBBBBBBBBBB", "collect_output", `{"module_id":700000000003}`, r.clock.Now())
	got := r.results(2)
	if !slices.Contains(got, "not_allowed {}") || r.factory.count("start_job") != 1 {
		t.Errorf("%q %q", got, r.factory.calls)
	}
	if r.factory.count("collect_output") != 1 {
		t.Errorf("a collect is held too: %q", got)
	}
}

// Collects go on, and a site that cannot be reached does not end the hold.
func TestAHoldStopsStartsOnly(t *testing.T) {
	r := newProdRig(t, "local")
	r.factory.takes = 5 * second
	r.site.plan = strings.Replace(planB("66"), `}],`, `},{"module":"P #700000000003","item":"B","recipeId":67,"runs":2}],`, 1)
	for r.factory.count("start_job") == 0 {
		r.pass(second)
	}
	r.site.holdTo = r.clock.Now().Add(3 * time.Minute)
	r.loop.nextTick = r.clock.Now()
	r.pass(30 * second)
	r.harness.site.setDown(true)
	r.pass(100 * second)
	if r.factory.count("collect_output") != 1 || r.factory.count("start_job") != 1 {
		t.Errorf("%q", r.factory.calls)
	}
	r.harness.site.setDown(false)
	r.pass(2 * time.Minute)
	if r.factory.count("start_job") < 2 {
		t.Errorf("it does not go on: %q", r.factory.calls)
	}
}

// The time of day jumps during the hold: it lasts as long as before.
func TestAHoldDoesNotGoByTheTimeOfDay(t *testing.T) {
	for _, jump := range []time.Duration{10 * time.Hour, -10 * time.Hour} {
		r := newProdRig(t, "local", func(r *prodRig) { r.clock.now = time.Now() })
		r.site.plan = planB("66")
		begun := r.clock.Now()
		r.site.holdTo = begun.Add(3 * time.Minute)
		r.pass(30 * second)
		r.clock.now = clocktest.JumpWall(r.clock.now, jump)
		r.loop.nextTick = r.clock.Now()
		r.pass(2 * time.Minute)
		if n := r.factory.count("start_job"); n != 0 {
			t.Errorf("%v: %d starts %v after the hold began", jump, n, r.clock.Now().Sub(begun))
		}
		r.pass(5 * time.Minute)
		if r.factory.count("start_job") == 0 {
			t.Errorf("%v: it does not go on", jump)
		}
	}
}
