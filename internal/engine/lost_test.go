package engine

import (
	"testing"
	"time"
)

func TestClientThatLosesEveryStart(t *testing.T) {
	r := newRig(t, step7(5))
	for range 100 {
		r.game.on("start_job", lost(nil))
	}
	r.tick()
	r.run(9 * time.Minute)
	r.wantCalls("start_job", DefaultMaxLostActions)
	r.wantKind(Errors, 1)
	r.run(21 * time.Minute)
	// An answered stack_all lets another three through after each pause.
	if n := len(r.game.all("start_job")); n < 4 || n > 9 {
		t.Errorf("%d starts in 30 min", n)
	}
}

func TestLostActionsStopEndsWhenThePilotSteps(t *testing.T) {
	for name, act := range map[string]func(*rig){
		"control": func(r *rig) {
			r.control.State = StatePaused
			r.after(Tick)
			r.control.State = StateRunning
		},
		"goal": func(r *rig) { r.GoalChanged() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, step7(5))
			r.game.on("start_job", lost(nil), lost(nil), lost(nil))
			r.tick()
			r.run(5 * time.Minute)
			r.wantCalls("start_job", 3)
			act(r)
			r.run(3 * Tick)
			r.wantCalls("start_job", 4)
		})
	}
}

func TestConfirmedStartsAreNotFailures(t *testing.T) {
	r := newRig(t, step7(500))
	for i := range 8 {
		ours := job(string(rune('1'+i)), "7", "running", 50, true)
		r.game.on("start_job", lost(r.put("1", ours)))
	}
	r.tick()
	r.produce(6 * time.Minute)
	if n := len(r.kinds(Started)); n < 5 {
		t.Errorf("%d starts", n)
	}
	r.wantKind(Errors, 0)
}

func TestLostActionsPauseLonger(t *testing.T) {
	r := newRig(t, step7(5))
	r.Config.MaxLostActions = 100
	r.tick()
	r.game.finish("1")
	for range 4 {
		r.game.on("collect_output", lost(nil))
	}
	for range 400 {
		r.after(time.Second)
	}
	calls := r.wantCalls("collect_output", 5)
	for i, want := range []time.Duration{TCalm, 2 * TCalm, TCalmMax, TCalmMax} {
		if gap := calls[i+1].at.Sub(calls[i].at); gap != want {
			t.Errorf("gap %d is %v, want %v", i, gap, want)
		}
	}
}

func TestRefusalEndsTheActionCalmDown(t *testing.T) {
	r := newRig(t, step7(5))
	r.tick()
	r.game.finish("1")
	r.game.on("collect_output", lost(nil), lost(nil), answer{raw: gameError("refused", "")}, lost(nil))
	r.run(5 * time.Minute)
	calls := r.game.all("collect_output")
	if len(calls) < 5 {
		t.Fatal(calls)
	}
	if gap := calls[4].at.Sub(calls[3].at); gap >= 2*TCalm {
		t.Errorf("pause %v after an answered action", gap)
	}
}

func TestConfirmationByStateEndsTheCalmDown(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(r.put("1", job("50", "7", "ready", 5, true))))
	r.game.on("collect_output", lost(r.put("1", "")))
	r.tick()
	r.control.State = StatePaused // No other action answers meanwhile.
	r.after(TCalm)
	if r.lostInRow != 0 || r.calm != 0 {
		t.Errorf("a confirmed start: %d lost, %v", r.lostInRow, r.calm)
	}
	r.control.State = StateRunning
	r.after(Tick)
	r.wantCalls("collect_output", 1)
	if r.lostInRow != 1 {
		t.Fatal("the collect was not lost")
	}
	r.control.State = StatePaused
	r.after(TCalm)
	if r.lostInRow != 0 || r.calm != 0 {
		t.Errorf("a confirmed collect: %d lost, %v", r.lostInRow, r.calm)
	}
}
