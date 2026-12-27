package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	a := &account{id: "a", fleet: &Fleet{Clock: clock, stopping: stopping}, wake: make(chan struct{}, 1)}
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
