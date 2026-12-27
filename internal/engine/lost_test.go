package engine

import (
	"strconv"
	"strings"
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
	if n := len(r.game.all("start_job")); n < 4 || n > 5 {
		t.Errorf("%d starts in 30 min", n)
	}
}

func TestLostActionsStopEndsWhenThePilotSteps(t *testing.T) {
	for name, act := range map[string]func(*rig){
		"resume": func(r *rig) { r.control.Resume++ },
		"goal":   func(r *rig) { r.control.Goal = "new" },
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
	if len(r.lostInRow) != 0 || r.calm != 0 {
		t.Errorf("a confirmed start: %v lost, %v", r.lostInRow, r.calm)
	}
	r.control.State = StateRunning
	r.after(Tick)
	r.wantCalls("collect_output", 1)
	if r.lostInRow["collect_output"] != 1 {
		t.Fatal("the collect was not lost")
	}
	r.control.State = StatePaused
	r.after(TCalm)
	r.after(Tick)
	if r.lostInRow["collect_output"] != 1 {
		t.Error("two readings without the job confirm the collect")
	}
	r.after(Tick)
	if len(r.lostInRow) != 0 || r.calm != 0 {
		t.Errorf("a confirmed collect: %v lost, %v", r.lostInRow, r.calm)
	}
}

// ready puts a finished job of ours into a module.
func (r *rig) ready(module, id string) {
	r.own[module] = id
	r.put(module, job(id, "8", "ready", 1, true))()
}

func TestOtherAnswersDoNotLetLostStartsThrough(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	for range 100 {
		r.game.on("start_job", lost(nil))
	}
	r.tick()
	for i := range 30 {
		r.ready("2", strconv.Itoa(100+i))
		r.run(time.Minute)
	}
	if n := len(r.game.all("collect_output")); n < 20 {
		t.Errorf("%d collects", n)
	}
	if n := len(r.game.all("stack_all")); n < 2 {
		t.Errorf("%d stack_all", n)
	}
	starts := r.game.all("start_job")
	for i, first := range starts {
		n := 0
		for _, c := range starts[i:] {
			if c.at.Sub(first.at) < 10*time.Minute {
				n++
			}
		}
		if n > 3 {
			t.Errorf("%d starts within 10 min of %v", n, first.at)
		}
	}
	if len(starts) < 4 {
		t.Errorf("%d starts: they never resume", len(starts))
	}
	for _, d := range r.wantKind(Errors, len(starts)-2) { // One at every stop.
		if !strings.Contains(d.Text, "start_job") {
			t.Errorf("%+v", d)
		}
	}
}

func TestLostCollectsDoNotStopStarts(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.tick()
	r.ready("2", "100")
	for range 100 {
		r.game.on("collect_output", lost(nil))
	}
	r.run(4 * time.Minute)
	r.wantCalls("collect_output", 3)
	r.put("1", "")() // Cancelled: the plan has it started again.
	r.run(2 * time.Minute)
	r.wantCalls("start_job", 2)
	r.run(3 * time.Minute)
	r.wantCalls("collect_output", 3)
	if d := r.wantKind(Errors, 1)[0]; !strings.Contains(d.Text, "collect_output") {
		t.Errorf("%+v", d)
	}
}

func TestEveryKindHasItsOwnStop(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.add("2")
	r.Config.LostActionsPause = time.Hour
	for range 100 {
		r.game.on("start_job", lost(nil))
		r.game.on("collect_output", lost(nil))
		r.game.on("stack_all", lost(nil))
	}
	r.tick()
	r.ready("2", "100")
	r.run(50 * time.Minute)
	for _, command := range []string{"start_job", "collect_output", "stack_all"} {
		r.wantCalls(command, 3)
	}
	r.wantKind(Errors, 3)
}

func TestStopIsNotAModuleLeftFree(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(nil), lost(nil), lost(nil))
	r.tick()
	r.run(12 * time.Minute)
	r.wantCalls("start_job", 4)
	r.wantKind(Stuck, len(r.heldText())) // Only that a lost start holds its recipe.
}

func TestRestoredLossesCount(t *testing.T) {
	r := newRig(t, step7(5))
	r.game.on("start_job", lost(nil), lost(nil), lost(nil))
	r.tick()
	r.run(TCalm + 2*Tick)
	r.wantCalls("start_job", 2)
	r.restart()
	r.run(9 * time.Minute)
	r.wantCalls("start_job", 3)
}
