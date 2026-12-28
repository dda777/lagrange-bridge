package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/wallclock/clocktest"
)

func newTestAccount() (*account, *clocktest.Clock, context.CancelFunc) {
	clock := clocktest.New()
	stopping, stop := context.WithCancel(context.Background())
	a := &account{id: "a", fleet: &Fleet{Clock: clock, stopping: stopping}, wake: make(chan struct{}, 1), log: slog.New(slog.DiscardHandler)}
	a.setUp()
	return a, clock, stop
}

func rowWith(goal string) *Account {
	return &Account{ID: "a", Production: site.Production{State: site.StateRunning, Mode: site.ModeServer, Goal: goal}}
}

// A list that was on its way while a plan was made names the goal before it. The
// engine must not see the goal go back and forth: each change renews the budget.
func TestAListOlderThanThePlan(t *testing.T) {
	a, clock, stop := newTestAccount()
	defer stop()
	a.update(rowWith("1"), clock.Now())
	a.sync()
	asked := clock.Now()
	clock.Advance(time.Second)
	a.gate.Heard(&rowWith("2").Production) // As the plan has said.
	a.plannedAt = clock.Now()
	a.update(rowWith("1"), asked)
	if a.sync(); a.gate.Control().Goal != "2" {
		t.Error("the goal went back")
	}
	clock.Advance(time.Second)
	a.update(rowWith("3"), clock.Now())
	if a.sync(); a.gate.Control().Goal != "3" {
		t.Error("the next list does not count")
	}
}

// Off the list, or while the program stops, the engine may not act, also if that
// happens in the middle of a tick.
func TestNothingBeginsOffTheListOrWhileStopping(t *testing.T) {
	a, clock, stop := newTestAccount()
	a.update(rowWith("1"), clock.Now())
	state := func() string { a.sync(); return a.gate.Control().State }
	if state() != engine.StateRunning {
		t.Fatal(state())
	}
	a.update(nil, clock.Now())
	if state() == engine.StateRunning {
		t.Error("it may act although it is off the list")
	}
	a.update(rowWith("1"), clock.Now())
	if state() != engine.StateRunning {
		t.Error("back on the list, it may not act")
	}
	stop()
	if state() == engine.StateRunning {
		t.Error("it may act while the program stops")
	}
}

// The hold counts from the moment the list came, also if the row is taken over
// later, or not at all because a plan is newer.
func TestTheHoldOfAList(t *testing.T) {
	a, clock, stop := newTestAccount()
	defer stop()
	row := rowWith("1")
	row.HoldStartsMs = 60_000
	a.plannedAt = clock.Now()
	a.update(row, clock.Now().Add(-time.Second))
	clock.Advance(20 * time.Second)
	a.update(rowWith("1"), clock.Now())
	goal := func() string { a.sync(); return a.gate.Control().Goal }
	if goal() != "" {
		t.Error("it may start jobs")
	}
	clock.Advance(39 * time.Second)
	if goal() != "" {
		t.Error("it may start jobs too early")
	}
	clock.Advance(time.Second)
	if goal() != "1" {
		t.Error("the hold does not end")
	}
	// A countdown is no news that the goroutine is woken for.
	<-a.wake
	row.HoldStartsMs = 1
	a.update(row, clock.Now())
	if len(a.wake) != 0 {
		t.Error("woken")
	}
}

// The api names the hold in the refusal of a start and in a plan too.
func TestTheHoldOfAReply(t *testing.T) {
	hold := map[string]func(a *account){
		"refusal": func(a *account) {
			if _, err := a.remote.Call(context.Background(), "start_job", startArgs()); !errors.Is(err, gp.ErrNotStarted) {
				t.Error(err)
			}
			if !a.remote.holdUntil.IsZero() {
				t.Error("collects are held too")
			}
		},
		"plan": func(a *account) {
			if _, err := a.askPlan(context.Background(), json.RawMessage(`{}`), json.RawMessage(`{}`)); err != nil {
				t.Error(err)
			}
		},
	}
	for name, f := range hold {
		a, clock, stop := newTestAccount()
		r, _ := serverFor(t, func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/bridge/engine/plan" {
				answer(w, 200, map[string]any{"printOrder": []any{}, "holdStartsMs": 60_000})
				return
			}
			fail(w, 409, "hold", "until", clock.Now().Add(time.Minute).UnixMilli(), "holdStartsMs", 60_000)
		})
		a.remote.client, a.fleet.Client = r.client, r.client
		a.update(rowWith("1"), clock.Now())
		a.sync()
		if a.gate.Control().Goal != "1" {
			t.Fatal(a.gate.Control())
		}
		f(a)
		if clock.Advance(59 * time.Second); a.gate.Control().Goal != "" {
			t.Errorf("%s: no hold", name)
		}
		if clock.Advance(time.Second); a.gate.Control().Goal != "1" {
			t.Errorf("%s: the hold does not end", name)
		}
		stop()
	}
}

func TestStoppingEndsAReading(t *testing.T) {
	arrived := make(chan struct{})
	r, _ := serverFor(t, func(_ http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body) // Only then does the server notice the end of the connection.
		close(arrived)
		<-req.Context().Done()
	})
	stopping, stop := context.WithCancel(context.Background())
	r.stopping = stopping
	result := make(chan error, 1)
	go func() {
		_, err := r.Call(context.Background(), "list_industry", map[string]json.RawMessage{})
		result <- err
	}()
	<-arrived
	stop()
	select {
	case err := <-result:
		if !errors.Is(err, gp.ErrOutcomeUnknown) {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reading goes on")
	}
}

// An account the api refuses every call of is asked for less and less often.
func TestAnAccountThatOnlyFailsBacksOff(t *testing.T) {
	r := newRig(t)
	p := r.api.pilot("acc_1", map[string]int{"7": 5}, "1")
	p.fault = func(string) string { return offline }
	r.start(t.TempDir())
	r.pass(20 * time.Minute)
	r.api.with(func() {
		if n := p.calls["list_industry"]; n < 5 || n > 30 {
			t.Errorf("%d calls in 20 minutes", n)
		}
		p.fault = nil
	})
	r.until("the goal", p.reached)
}
