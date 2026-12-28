package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/produce"
	"github.com/dda777/lagrange-bridge/internal/site"
)

// speed is how much faster than real these tests run. A tick is 23 ms then.
const speed = 300

type rig struct {
	t     *testing.T
	api   *fakeAPI
	clock *fastClock
	fleet *Fleet
	log   *logs
	stop  func()
}

func newRig(t *testing.T) *rig {
	clock := newFastClock(speed)
	return &rig{t: t, clock: clock, api: newFakeAPI(t, clock), log: &logs{}}
}

// start runs a fleet over dir until stop is called.
func (r *rig) start(dir string, change ...func(*Fleet)) *Fleet {
	f := &Fleet{Client: r.api.client(), StateDir: dir, Clock: r.clock, Log: r.log.logger()}
	for _, c := range change {
		c(f)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { f.Run(ctx); close(ended) }()
	r.stop = sync.OnceFunc(func() {
		cancel()
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			r.t.Error("the fleet does not stop")
		}
	})
	r.t.Cleanup(r.stop)
	r.fleet = f
	return f
}

func (r *rig) until(what string, ok func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		done := false
		r.api.with(func() { done = ok() })
		if done {
			return
		}
		if time.Now().After(deadline) {
			r.api.with(func() {
				for _, p := range r.api.pilots {
					r.t.Logf("%s: started %v cargo %v jobs %v calls %v held %d", p.id, p.started, p.cargo, p.jobs, p.calls, p.held)
				}
			})
			r.t.Fatalf("not in time: %s\n%.4000s", what, r.log)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// pass lets the time of the test go on.
func (r *rig) pass(d time.Duration) { time.Sleep(time.Duration(float64(d) / speed)) }

func (r *rig) wantStarted(p *fakePilot) {
	r.t.Helper()
	r.api.with(func() {
		for recipe, n := range p.want {
			if p.started[recipe] != n {
				r.t.Errorf("%s: %d runs of %s started, want %d", p.id, p.started[recipe], recipe, n)
			}
		}
	})
}

// The engine runs one account to its goal; once the pilot turns production off,
// nothing of the account is left but its state.
func TestAGoalFromStartToIdle(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 12, "8": 3}, "1", "2")
	f := r.start(t.TempDir())
	r.until("the goal", p.reached)
	r.wantStarted(p)
	r.until("the feed", func() bool { return p.told(engine.Collected) >= 4 && p.told(engine.Started) >= 4 })
	r.api.with(func() { p.row.State = site.StateIdle })
	r.until("the end of the goroutine", func() bool { return f.running.Load() == 0 })
	var calls int
	r.api.with(func() { calls = p.calls["list_industry"] })
	r.pass(time.Minute)
	r.api.with(func() {
		if p.calls["list_industry"] != calls {
			t.Error("the game is still asked")
		}
		p.row.State, p.want = site.StateRunning, map[string]int{"7": 14, "8": 3}
		p.row.Goal = "2"
	})
	r.until("the next goal", p.reached)
	r.wantStarted(p)
	if s, err := produce.NewStateFile(f.stateDir("acc_1")).Load(); err != nil || s.Goal != "2" {
		t.Errorf("%+v %v", s, err)
	}
	if strings.Contains(r.log.String(), testSecret) {
		t.Error("the secret is in the log")
	}
}

// Everything that can go wrong with a call goes wrong, again and again. No run is
// started twice and the goal is reached.
func TestAGoalWithFailures(t *testing.T) {
	faults := []string{lostAnswer, lostCall, lateCall, pipeDone, pipeLost, cutDone, cutBefore, errorDone, errorBefore, expired, queued, offline, notSentKind, notAllowed, gameRefuses, brokenJSON}
	r := newRig(t)
	dir := t.TempDir()
	var pilots []*fakePilot
	for i := range 24 {
		p := r.api.pilot(fmt.Sprintf("acc_%d", i), map[string]int{"7": 11, "8": 6, "9": 5}, "1", "2", "3")
		rnd := rand.New(rand.NewSource(int64(i)))
		left := 14
		p.fault = func(command string) string {
			chance := 0.03
			if isAction(command) {
				chance = 0.5
			}
			if left == 0 || rnd.Float64() > chance {
				return ""
			}
			left--
			if !isAction(command) { // It is not executed later, there is nothing to execute.
				return []string{lostCall, cutBefore, errorBefore, offline, expired}[rnd.Intn(5)]
			}
			return faults[rnd.Intn(len(faults))]
		}
		pilots = append(pilots, p)
	}
	all := func() bool {
		return !slices.ContainsFunc(pilots, func(p *fakePilot) bool { return !p.reached() })
	}
	// The engine is started anew in the middle of it, and the api is away.
	r.start(dir)
	r.pass(5 * time.Minute)
	r.stop()
	r.start(dir)
	r.pass(3 * time.Minute)
	r.api.with(func() { r.api.down = true })
	r.pass(time.Minute)
	r.api.with(func() { r.api.down, r.api.holdAll = false, r.clock.Now().Add(90*time.Second) })
	r.until("all goals", all)
	r.pass(5 * time.Minute) // What was on its way arrives.
	for _, p := range pilots {
		r.wantStarted(p)
	}
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
}

// The program is killed while the api waits for the game. Whatever becomes of
// that start, the next run of the program does not start the work again.
func TestKilledDuringAStart(t *testing.T) {
	for name, c := range map[string]struct {
		fault string
		runs  int
	}{
		"executed":               {lostAnswer, 5},
		"executed a minute late": {lateCall, 5},
		"never executed":         {lostCall, 5},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			p := r.api.pilot("acc_1", map[string]int{"7": c.runs}, "1", "2")
			dir, kept := t.TempDir(), t.TempDir()
			arrived, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			p.inCall = func(command string) {
				if command == "start_job" {
					once.Do(func() { close(arrived); <-release })
				}
			}
			var second time.Time // the start after the lost one
			p.fault = func(command string) string {
				switch {
				case command != "start_job":
				case p.calls[command] == 1:
					return c.fault
				case second.IsZero():
					second = r.clock.Now()
				}
				return ""
			}
			r.start(dir, func(f *Fleet) { f.Grace = time.Millisecond })
			<-arrived
			// What is on the disk now is all a killed program leaves behind.
			copyTree(t, dir, kept)
			s, err := produce.NewStateFile(filepath.Join(kept, "accounts", "acc_1")).Load()
			var sent time.Time
			for _, list := range s.Unconfirmed {
				sent = list[0].At
			}
			if err != nil || len(s.Unconfirmed) != 1 || sent.IsZero() {
				t.Fatalf("the start is not on the disk: %+v %v", s, err)
			}
			r.stop()
			// However long the computer took to get here, the api answers and the
			// program is back at the moment of the start: all of the hold is ahead.
			r.clock.stopAt(sent)
			// The api has a hold of its own; without it the engine must hold too.
			r.api.with(func() { r.api.settle = 0 })
			close(release)
			r.until("the end of the lost call", func() bool { return p.calls["start_job"] == 1 })
			r.clock.goOn()
			r.start(kept)
			r.until("the goal", p.reached)
			r.pass(4 * time.Minute)
			r.wantStarted(p)
			// The hold counts from the start, not from the restart.
			if waited := second.Sub(sent); c.fault == lostCall && waited < unconfirmedFor {
				t.Errorf("started again %v after the lost start, want %v at least", waited, unconfirmedFor)
			}
		})
	}
}

// Told to stop while an action is on its way, the program waits for the answer
// and saves what it was.
func TestStoppedDuringAStart(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 5}, "1")
	arrived, release := make(chan struct{}), make(chan struct{})
	p.inCall = func(command string) {
		if command == "start_job" {
			close(arrived)
			<-release
		}
	}
	f := r.start(t.TempDir())
	<-arrived
	go func() { time.Sleep(50 * time.Millisecond); close(release) }()
	r.stop()
	s, err := produce.NewStateFile(f.stateDir("acc_1")).Load()
	if err != nil || len(s.Unconfirmed) != 0 || s.Own["1"] == "" || s.StartedRuns["7"] != 5 {
		t.Errorf("%+v %v", s, err)
	}
	r.api.with(func() {
		if p.told(engine.Started) != 1 {
			t.Errorf("the last lines of the feed are lost: %+v", p.decisions)
		}
	})
}

// A state that cannot be read stops this account and says so. The file stays as
// it is, and the others work.
func TestDamagedState(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	bad := r.api.pilot("bad", map[string]int{"7": 5}, "1")
	good := r.api.pilot("good", map[string]int{"7": 5}, "1")
	path := filepath.Join(dir, "accounts", "bad", "engine.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"Version":1,"Own":{"1"`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.start(dir)
	r.until("the other goal and the report", func() bool { return good.reached() && bad.told(engine.Errors) > 0 })
	r.pass(5 * time.Minute)
	r.api.with(func() {
		if len(bad.calls) != 0 {
			t.Errorf("the game is called: %v", bad.calls)
		}
		if n := bad.told(engine.Errors); n != 1 || strings.Contains(bad.decisions[0].Text, dir) {
			t.Errorf("%+v", bad.decisions)
		}
	})
	if data, _ := os.ReadFile(path); string(data) != `{"Version":1,"Own":{"1"` {
		t.Errorf("the file was changed: %s", data)
	}
	// Repaired, it goes on without a restart.
	state, _ := json.Marshal(engine.State{Version: engine.StateVersion})
	if err := os.WriteFile(path, state, 0o600); err != nil {
		t.Fatal(err)
	}
	r.until("the goal after the repair", bad.reached)
}

// One account whose calls hang, one that gets nonsense, one whose engine panics:
// the others reach their goals meanwhile.
func TestOneAccountDoesNotDisturbTheOthers(t *testing.T) {
	r := newRig(t)
	release := make(chan struct{})
	slow := r.api.pilot("slow", map[string]int{"7": 5}, "1")
	slow.inCall = func(string) { <-release }
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	angry := r.api.pilot("angry", map[string]int{"7": 5}, "1")
	angry.fault = func(string) string { return errorBefore }
	panics := r.api.pilot("panics", map[string]int{"7": 5}, "1")
	dull := r.api.pilot("dull", map[string]int{"7": 5}, "1") // Its plans hang.
	r.api.planFor = func(p *fakePilot, w http.ResponseWriter) bool {
		if p == dull {
			<-release
			return true
		}
		return false
	}
	var good []*fakePilot
	for i := range 20 {
		good = append(good, r.api.pilot(fmt.Sprintf("good_%d", i), map[string]int{"7": 5, "8": 5}, "1", "2"))
	}
	crash := func(id string) {
		if id == "panics" {
			panic("no such luck")
		}
	}
	testTick = crash
	r.start(t.TempDir())
	r.until("the goals of the others", func() bool {
		return !slices.ContainsFunc(good, func(p *fakePilot) bool { return !p.reached() }) && panics.told(engine.Errors) > 0
	})
	for _, p := range good {
		r.wantStarted(p)
	}
	r.api.with(func() {
		if n := angry.calls["list_industry"]; n > 40 {
			t.Errorf("%d calls for an account that only fails", n)
		}
		if len(panics.calls) != 0 {
			t.Error(panics.calls)
		}
	})
	r.stop() // With calls that hang: they are given up.
	testTick = nil
}

// While the api is away nobody storms it, and after its start the engine waits
// for the end of the hold.
func TestAPIRestart(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 5}, "1")
	var opens time.Time
	r.api.with(func() { opens = r.clock.Now().Add(90 * time.Second); r.api.holdAll = opens })
	r.start(t.TempDir())
	r.until("the first start", func() bool { return p.starts > 0 })
	r.api.with(func() {
		if p.held > 1 {
			t.Errorf("%d actions were tried although the api had named the end of the hold", p.held)
		}
	})
	r.until("the goal", p.reached)
	r.wantStarted(p)
}

// The pilot pauses, excludes a module or changes the goal: it counts at once.
func TestPauseAndResume(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 100}, "1")
	r.start(t.TempDir())
	r.until("some starts", func() bool { return p.starts >= 2 })
	var starts, readings int
	r.api.with(func() { p.row.State, starts, readings = site.StatePaused, p.starts, p.calls["list_industry"] })
	r.pass(3 * time.Minute)
	r.api.with(func() {
		if p.starts != starts || p.calls["list_industry"] == readings {
			t.Errorf("%d starts while paused, %d readings", p.starts-starts, p.calls["list_industry"]-readings)
		}
		p.row.State, p.row.Excluded = site.StateRunning, []string{"1"}
	})
	r.pass(3 * time.Minute)
	r.api.with(func() {
		if p.starts != starts {
			t.Error("a start in an excluded module")
		}
		p.row.Excluded = nil
	})
	r.until("more starts", func() bool { return p.starts > starts })
}

// The queue of the site takes four calls, and drops one that has waited for 20 s: a tick with
// many actions sends each of them when the last one was answered.
func TestManyActionsWaitForEachOther(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 60}, "1", "2", "3", "4", "5")
	r.start(t.TempDir())
	r.until("the goal", p.reached)
	r.wantStarted(p)
	r.api.with(func() {
		actions, readings := p.calls["start_job"]+p.calls["collect_output"], p.calls["list_industry"]
		t.Logf("%d actions, %d readings", actions, readings)
		if p.queued != 1 || p.held > 0 {
			t.Errorf("%d calls at a time, %d actions refused", p.queued, p.held)
		}
	})
}

// The bridge connects again: the account keeps its goroutine. If it stays away,
// the goroutine ends, and the state brings the account back.
func TestBridgeOffline(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 15}, "1")
	f := r.start(t.TempDir())
	r.until("a start", func() bool { return p.starts == 1 })
	r.api.with(func() { p.hidden = true })
	r.pass(10 * time.Second)
	r.api.with(func() { p.hidden = false })
	r.until("the second start", func() bool { return p.starts == 2 })
	if n := strings.Count(r.log.String(), "the account starts"); n != 1 {
		t.Errorf("%d goroutines", n)
	}
	r.api.with(func() { p.hidden = true })
	r.until("the end", func() bool { return f.running.Load() == 0 })
	r.api.with(func() { p.hidden = false })
	r.until("the goal", p.reached)
	r.wantStarted(p)
}

func TestTheLimitOfAccounts(t *testing.T) {
	r := newRig(t)
	for i := range 5 {
		r.api.pilot(fmt.Sprintf("acc_%d", i), map[string]int{"7": 1}, "1")
	}
	f := r.start(t.TempDir(), func(f *Fleet) { f.MaxAccounts = 3 })
	r.pass(time.Minute)
	if n := f.running.Load(); n != 3 || strings.Count(r.log.String(), "the limit of accounts") != 1 {
		t.Errorf("%d accounts\n%s", n, r.log)
	}
}

func TestAnIDDoesNotBecomeAPath(t *testing.T) {
	f := &Fleet{StateDir: "s"}
	for _, id := range []string{"../../x", "a/b", ".", "", strings.Repeat("x", 65)} {
		if dir := f.stateDir(id); filepath.Dir(dir) != filepath.Join("s", "accounts") || !strings.HasPrefix(filepath.Base(dir), "sha256.") {
			t.Errorf("%q: %s", id, dir)
		}
	}
	if f.stateDir("acc_1") != filepath.Join("s", "accounts", "acc_1") {
		t.Error(f.stateDir("acc_1"))
	}
}

// A plan the api cannot calculate says nothing about whether production runs, and
// it is asked for less and less often.
func TestAPlanThatCannotBeCalculated(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 5}, "1")
	refuse := true
	r.api.planFor = func(_ *fakePilot, w http.ResponseWriter) (handled bool) {
		r.api.with(func() { handled = refuse })
		if handled {
			fail(w, 409, "no_plan")
		}
		return handled
	}
	r.start(t.TempDir())
	r.pass(20 * time.Minute)
	r.api.with(func() {
		if r.api.planned > 10 || p.starts != 0 {
			t.Errorf("%d plans asked for in 20 minutes, %d starts", r.api.planned, p.starts)
		}
		refuse = false
	})
	r.until("the goal", p.reached)
}

func TestHealth(t *testing.T) {
	r := newRig(t)
	f := r.start(t.TempDir())
	r.until("the first list", func() bool { return f.listed.Load() > 0 })
	r.api.with(func() { r.api.down = true })
	r.pass(10 * time.Minute)
	if h := f.Health(); !h.OK {
		t.Errorf("unhealthy because the api is away: %+v", h)
	}
	r.stop()
	r.pass(2 * aliveFor)
	if h := f.Health(); h.OK {
		t.Errorf("%+v", h)
	}
}

// The engine has just been moved to the site, and the last start of the bridge's
// own engine shows only after a while. Nothing is started before the hold ends,
// not after a restart either, and then only what is still to be done.
func TestMovedHereWithALostStart(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 5, "8": 3}, "1", "2")
	now := r.clock.Now()
	r.api.with(func() {
		p.holdStarts = now.Add(3 * time.Minute)
		start := map[string]json.RawMessage{"module_id": json.RawMessage(`2`), "recipe_id": json.RawMessage(`7`), "runs": json.RawMessage(`5`)}
		p.late, p.lateAt = []func(){func() { r.api.play(p, "start_job", start, now.Add(100*time.Second)) }}, []time.Time{now.Add(100 * time.Second)}
	})
	dir := t.TempDir()
	r.start(dir)
	r.pass(50 * time.Second)
	r.stop()
	r.start(dir)
	r.until("the other work", func() bool { return p.started["8"] == 3 })
	r.pass(2 * time.Minute)
	r.wantStarted(p)
	r.api.with(func() {
		if p.heldStarts != 0 {
			t.Errorf("%d starts were tried during the hold", p.heldStarts)
		}
	})
}

// A hold in the middle of the work: what is ready is collected.
func TestAHoldOfTheAPIStopsStartsOnly(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 10}, "1")
	r.start(t.TempDir())
	r.until("a start", func() bool { return p.starts == 1 })
	var until time.Time
	r.api.with(func() { until = r.clock.Now().Add(4 * time.Minute); p.holdStarts = until })
	r.until("a collect", func() bool { return p.cargo["7"] == 5 })
	r.api.with(func() {
		if !r.clock.Now().Before(until) || p.starts != 1 {
			t.Errorf("the collect was held too, %d starts", p.starts)
		}
	})
	r.until("the goal", p.reached)
	r.wantStarted(p)
	r.api.with(func() {
		if p.heldStarts > 1 { // One if the hold is younger than the last list.
			t.Errorf("%d starts were tried during the hold", p.heldStarts)
		}
	})
}

// With a wrong secret the api refuses the list for ever. The program goes on, as
// a restart would not help, but its log says so again and again.
func TestARefusedListIsRepeatedInTheLog(t *testing.T) {
	r := newRig(t)
	r.start(t.TempDir(), func(f *Fleet) { f.Client.secret = testSecret + "x" })
	r.pass(30 * time.Minute)
	n := strings.Count(r.log.String(), "level=ERROR")
	if n < 4 || n > 7 || !strings.Contains(r.log.String(), "API_BRIDGE_ENGINE_SECRET") || strings.Contains(r.log.String(), testSecret) {
		t.Errorf("%d lines\n%s", n, r.log)
	}
	if !r.fleet.Health().OK {
		t.Error("unhealthy")
	}
}
