package engine

import (
	"encoding/json"
	"testing"
	"time"
)

// The clock was ahead when the state was saved.
func TestRestoredTimesAreBounded(t *testing.T) {
	r, _ := longJob(t, true)
	r.run(Tick)
	r.remember("1", Attempt{RecipeID: "8", Runs: 1, At: r.clock.now, Lost: true})
	r.remember("9", Attempt{RecipeID: "8", Runs: 1, At: r.clock.now, Lost: true})
	s := r.Snapshot()
	year := 365 * 24 * time.Hour
	known := s.Jobs["1"]
	known.Due = known.Due.Add(year)
	s.Jobs["1"] = known
	s.Jobs["7"] = KnownJob{JobID: "3", State: "paused", Entry: json.RawMessage(`{"module_id":7,"name":"P","online":true,"job":{"job_id":3,"recipe_id":7,"state":"paused"}}`), Read: true, Due: r.clock.now.Add(year)}
	s.Jobs["8"] = KnownJob{JobID: "4", Entry: json.RawMessage(`broken`), Due: r.clock.now.Add(year)}
	s.MissingSince["1"] = r.clock.now.Add(year)
	s.Unconfirmed["1"][0].At = r.clock.now.Add(year)
	s.Acted, s.Stacked, s.CalmUntil = r.clock.now.Add(year), r.clock.now.Add(year), r.clock.now.Add(year)
	s.StoppedUntil = map[string]time.Time{"start_job": r.clock.now.Add(year)}
	r.Engine = r.reborn()
	r.Restore(s)
	got, now := r.Snapshot(), r.clock.now
	for name, c := range map[string]struct{ at, want time.Time }{
		"due":     {got.Jobs["1"].Due, now.Add(2 * time.Hour)},
		"paused":  {got.Jobs["7"].Due, now},
		"broken":  {got.Jobs["8"].Due, now},
		"missing": {got.MissingSince["1"], now},
		"attempt": {got.Unconfirmed["1"][0].At, now},
		"acted":   {got.Acted, now},
		"stacked": {got.Stacked, now},
		"calm":    {got.CalmUntil, now.Add(TCalmMax)},
		"stopped": {got.StoppedUntil["start_job"], now.Add(DefaultLostActionsPause)},
	} {
		if !c.at.Equal(c.want) {
			t.Errorf("%s: %v, want %v", name, c.at, c.want)
		}
	}
}

func TestRestoredFinishTimeInTheFutureEndsWithTheJob(t *testing.T) {
	r, _ := vanished(t)
	r.after(Tick)
	k := r.jobs["3"]
	k.Due = k.Due.Add(365 * 24 * time.Hour)
	r.jobs["3"] = k
	r.restart()
	r.run(35 * time.Minute)
	if len(r.givenUp()) != 1 {
		t.Errorf("%+v", r.feed)
	}
}

// A right finish time is not cut.
func TestRestoredFinishTimeIsKept(t *testing.T) {
	r, _ := longJob(t, true)
	due := r.Snapshot().Jobs["1"].Due
	r.clock.now = r.clock.now.Add(time.Hour)
	r.restart()
	if got := r.Snapshot().Jobs["1"].Due; !got.Equal(due) {
		t.Errorf("%v, want %v", got, due)
	}
}
