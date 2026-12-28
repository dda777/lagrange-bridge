package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

// sitePoll is the site's `poll` event, as the stream and the loop take it.
func (r *prodRig) sitePoll() {
	r.loop.polls.Add(1)
	r.loop.polled()
}

// due brings the rig to a moment at which the engine has work: both jobs are
// ready and the engine's next tick has come.
func (r *prodRig) due() (actions int) {
	r.t.Helper()
	r.pass(time.Minute)
	if len(r.factory.jobs) != 2 {
		r.t.Fatalf("%q", r.factory.calls)
	}
	for _, j := range r.factory.jobs {
		j.end = r.clock.Now()
	}
	r.clock.advance(20 * second)
	return r.factory.actions()
}

func TestOnlyNeverStacksForTheSite(t *testing.T) {
	r := newProdRig(t, "server", func(r *prodRig) { r.gate.Only = []string{printerA} })
	r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	r.call(c, callOne, "stack_all", `{}`, r.clock.Now())
	if got := r.results(1); got[0] != `not_allowed {}` {
		t.Errorf("%q", got)
	}
	// The module it is limited to still works.
	r.call(c, "BBBBBBBBBBBBBBBBBBBBBB", "start_job", startOne, r.clock.Now())
	if got := r.results(2); !strings.HasPrefix(got[1], "ok ") {
		t.Errorf("%q", got)
	}
	r.wantActions(1)
}

func TestNothingIsDoneBetweenAPollAndTheNewState(t *testing.T) {
	r := newProdRig(t, "local")
	n := r.due()
	r.site.set(func(p *site.Production) { p.State = "paused" })
	r.sitePoll()
	if _, ok := r.loop.nextWork(); ok {
		t.Error("the engine works before the new state is here")
	}
	r.pass(5 * time.Minute)
	r.wantActions(n)
}

func TestAPollDuringATickStopsItsAction(t *testing.T) {
	r := newProdRig(t, "local")
	n := r.due()
	var once sync.Once
	r.factory.hold = func(command string) {
		if command == "list_industry" {
			once.Do(func() {
				r.site.set(func(p *site.Production) { p.State = "paused" })
				r.loop.polls.Add(1)
			})
		}
	}
	r.pass(5 * time.Minute)
	r.wantActions(n)
}

func TestAPollDuringAPostIsNotAnsweredByIt(t *testing.T) {
	r := newProdRig(t, "local")
	r.pass(time.Minute)
	var once sync.Once
	r.harness.site.onPost = func() { once.Do(func() { r.loop.polls.Add(1) }) }
	r.clock.advance(20 * second)
	r.tick()
	if !r.loop.stale() {
		t.Error("the reply may be from before the change")
	}
	r.clock.advance(20 * second)
	r.tick()
	if r.loop.stale() {
		t.Error("still held after the next reply")
	}
}

func TestAPollWhileTheSiteCannotBeReached(t *testing.T) {
	r := newProdRig(t, "local")
	n := r.due()
	r.harness.site.setDown(true)
	r.sitePoll()
	r.pass(time.Minute)
	r.wantActions(n)
	// After 2 minutes without a word the rule for a silent site holds: own jobs
	// are collected, none is started.
	started := r.factory.count("start_job")
	r.pass(3 * time.Minute)
	if r.factory.count("start_job") != started || r.factory.count("collect_output") != 2 {
		t.Errorf("%q", r.factory.calls)
	}
}

// heldFactory blocks the first call of command until release.
func heldFactory(r *prodRig, command string) (entered chan struct{}, release func()) {
	entered, open := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.factory.mu.Lock()
	defer r.factory.mu.Unlock()
	r.factory.hold = func(c string) {
		if c != command {
			return
		}
		first := false
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-open
		}
	}
	release = sync.OnceFunc(func() { close(open) })
	r.t.Cleanup(release)
	return entered, release
}

func wait(t *testing.T, ch chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no " + what)
	}
}

// The fake game panics on two calls at once: there is one caller of the game.
func TestACallDuringAReadingWaits(t *testing.T) {
	r := newProdRig(t, "server")
	r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	entered, release := heldFactory(r, "list_industry")
	r.clock.advance(20 * second)
	wait(t, entered, "reading")
	r.call(c, callOne, "start_job", startOne, r.clock.Now())
	time.Sleep(50 * time.Millisecond)
	if n := r.factory.count("start_job"); n != 0 {
		t.Errorf("%d starts during a reading", n)
	}
	release()
	if got := r.results(1); !strings.HasPrefix(got[0], "ok ") {
		t.Errorf("%q", got)
	}
}

func TestNothingElseCallsTheGameDuringACall(t *testing.T) {
	r := newProdRig(t, "server")
	r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	entered, release := heldFactory(r, "start_job")
	r.call(c, callOne, "start_job", startOne, r.clock.Now())
	wait(t, entered, "start")
	readings := r.factory.count("list_industry")
	r.clock.advance(20 * second)
	c.send("poll")
	time.Sleep(50 * time.Millisecond)
	if r.factory.count("list_industry") != readings {
		t.Error("read the game while a call was under way")
	}
	release()
	r.results(1)
}

func TestACallDuringAnActionOfTheEngine(t *testing.T) {
	r := newProdRig(t, "local")
	entered, release := heldFactory(r, "start_job")
	r.start()
	c := r.conn()
	r.hello(c)
waiting:
	for range 30 {
		select {
		case <-entered:
			break waiting
		case <-time.After(20 * time.Millisecond):
			r.clock.advance(8 * second)
			// A ping keeps the stream from going silent. Another hello would
			// count the time passed once more and age the call below.
			c.events <- site.ServerEvent{Name: site.Ping}
		}
	}
	wait(t, entered, "start of the engine")
	r.call(c, callOne, "collect_output", `{"module_id":700000000002}`, r.clock.Now())
	time.Sleep(50 * time.Millisecond)
	release()
	// The engine is here: a call of the site is refused.
	if got := r.results(1); got[0] != `not_allowed {}` {
		t.Errorf("%q", got)
	}
}

func TestTheReadingOfTheEngineKeepsItsTime(t *testing.T) {
	r := newProdRig(t, "local")
	r.tick()
	r.clock.advance(30 * second)
	var read int64
	r.factory.hold = func(command string) {
		if command == "list_industry" && read == 0 {
			read = r.clock.Now().UnixMilli()
			return
		}
		r.clock.advance(10 * second)
	}
	r.loop.work(context.Background())
	if r.loop.industryAt == nil || *r.loop.industryAt != read {
		t.Errorf("stamped %v, read at %d", r.loop.industryAt, read)
	}
}

func TestOnlyThatNamesNoModule(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) { r.gate.Only = []string{"5"} })
	r.pass(3 * time.Minute)
	r.wantActions(0)
	r.loop.writeStatus(true)
	if p := r.status().Production; strings.HasPrefix(p.Engine, "producing") || !strings.Contains(p.Engine, "--only") {
		t.Errorf("%+v", p)
	}
	if n := strings.Count(r.log.String(), "none of the ids of --only"); n != 1 {
		t.Errorf("said %d times:\n%s", n, r.log.String())
	}
}

func TestTheFlagToAddIsNamed(t *testing.T) {
	for name, c := range map[string]struct{ bridge, site, state, hint string }{
		"site local, idle":     {"server", "local", "idle", "add --engine local"},
		"site local, running":  {"server", "local", "running", "add --engine local"},
		"site server, idle":    {"local", "server", "idle", "remove --engine local"},
		"site server, running": {"local", "server", "running", "remove --engine local"},
	} {
		r := newProdRig(t, c.bridge, func(r *prodRig) { r.site.production.Mode, r.site.production.State = c.site, c.state })
		r.pass(time.Minute)
		r.loop.writeStatus(true)
		if p := r.status().Production; !strings.Contains(p.Engine, c.hint) || strings.Count(r.log.String(), c.hint) != 1 {
			t.Errorf("%s: %q\n%s", name, p.Engine, r.log.String())
		}
	}
}

// The call is still due when it is accepted and no longer when the last check
// before the game is done: a keyring that takes its time.
func TestACallThatExpiresWhileTheKeyringIsRead(t *testing.T) {
	var slow bool
	r := newProdRig(t, "server", func(r *prodRig) {
		scope := r.gate.Scope
		r.gate.Scope = func() ([]string, error) {
			if slow {
				r.clock.advance(8 * second)
			}
			return scope()
		}
	})
	r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	slow = true
	r.call(c, callOne, "start_job", startOne, r.clock.Now().Add(-20*second))
	if got := r.results(1); got[0] != `expired {}` {
		t.Errorf("%q", got)
	}
	r.wantActions(0)
}

func TestASlowKeyringCancelsTheAction(t *testing.T) {
	r := newProdRig(t, "local")
	n := r.due()
	r.tick()
	var once sync.Once
	scope := r.gate.Scope
	r.gate.Scope = func() ([]string, error) {
		once.Do(func() { r.clock.advance(11 * second) })
		return scope()
	}
	r.loop.work(context.Background())
	r.wantActions(n)
	r.pass(time.Minute)
	if r.factory.actions() == n {
		t.Error("does not go on")
	}
}

func TestHelloIsMeasuredFromTheRequest(t *testing.T) {
	r := newProdRig(t, "server")
	r.start()
	c := r.conn()
	asked := r.clock.Now()
	r.posted(1)
	r.clock.advance(40 * second)
	// hello was long on its way: the site's time in it is that of the request.
	c.events <- site.ServerEvent{Name: "hello", Data: json.RawMessage(fmt.Sprintf(`{"serverTime":%d}`, asked.UnixMilli()))}
	r.call(c, callOne, "start_job", startOne, asked)
	if got := r.results(1); got[0] != `expired {}` {
		t.Errorf("%q", got)
	}
	r.wantActions(0)
}

func TestAnUnreadableListOfCallsIsSaid(t *testing.T) {
	r := newProdRig(t, "server")
	if err := os.WriteFile(filepath.Join(r.dir, "calls.jsonl"), []byte("x\ny\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop, _ := r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	r.call(c, callOne, "start_job", startOne, r.clock.Now())
	if got := r.results(1); got[0] != `not_sent {}` {
		t.Errorf("%q", got)
	}
	stop()
	r.wantActions(0)
	if s := r.status(); !strings.Contains(s.Calls, "cannot be read") || !strings.Contains(r.log.String(), "cannot be read") {
		t.Errorf("%+v", s)
	}
}
