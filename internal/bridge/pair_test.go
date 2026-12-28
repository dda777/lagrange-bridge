package bridge

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

// watchPairs fails for every snapshot whose cargo was read after an action and whose
// industry was read before it.
func (r *prodRig) watchPairs() {
	var actions []int64
	r.factory.hold = func(command string) {
		r.clock.advance(100 * time.Millisecond) // No two readings are of the same moment.
		if slices.Contains([]string{"start_job", "collect_output", "take", "loot"}, command) {
			actions = append(actions, r.clock.Now().UnixMilli())
		}
	}
	r.harness.site.refuse = func(s site.Snapshot) error {
		for _, at := range actions {
			if s.CargoAt != nil && s.IndustryAt != nil && *s.CargoAt >= at && *s.IndustryAt < at {
				r.t.Errorf("the cargo of %d with the industry of %d, and an action at %d", *s.CargoAt, *s.IndustryAt, at)
			}
		}
		return nil
	}
}

func jobsOf(s site.Snapshot) (n int) { return strings.Count(string(s.Industry), `"job_id"`) }

// The live case: the engine reads the modules and starts a job, and the next snapshot had
// that reading and the cargo from after the start.
func TestTheSnapshotAfterAStartShowsTheJob(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) { r.factory.takes = time.Hour })
	r.watchPairs()
	for r.factory.count("start_job") == 0 {
		r.pass(second)
	}
	from := r.harness.site.count()
	r.loop.cargoRead = time.Time{} // Due just now, as it was then.
	r.loop.hurry()
	r.pass(15 * second)
	s := r.harness.site.posts[from]
	if jobsOf(s) != 1 || s.IndustryAt == nil || s.CargoAt == nil || *s.IndustryAt > *s.CargoAt {
		t.Errorf("%s", s.Industry)
	}
}

func TestTheSnapshotAfterACollectShowsTheModuleFree(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) {
		r.factory.takes, r.factory.modules = 20*second, []string{printerA}
	})
	r.watchPairs()
	for r.factory.count("collect_output") == 0 {
		r.pass(second)
	}
	from := r.harness.site.count()
	r.loop.cargoRead = time.Time{}
	r.loop.hurry()
	r.pass(6 * second)
	if r.harness.site.count() == from {
		t.Fatal("no snapshot")
	}
	if s := r.harness.site.posts[from]; jobsOf(s) != 0 {
		t.Errorf("%s", s.Industry)
	}
}

// Long runs with short jobs, polls of the site and clicks of the pilot in between.
func TestNoSnapshotPairsTheCargoWithAnOlderIndustry(t *testing.T) {
	for _, mode := range []string{"local", "server"} {
		r := newProdRig(t, mode, func(r *prodRig) { r.factory.takes = second })
		r.watchPairs()
		for i := range 40 {
			r.pass(5 * second)
			switch i % 9 {
			case 2:
				r.loop.polled()
			case 5:
				r.byPilot(pilot, "collect_output", fmt.Sprintf(`{"module_id":%s}`, printerA))
			}
		}
		if n := r.factory.actions(); mode == "local" && n < 10 {
			t.Errorf("only %d actions", n)
		}
	}
}

// Then both parts stay as they were read together, with their own times: by the age of the
// industry the site knows that it is old.
func TestAFailedReadingAfterAStartSendsTheOldPair(t *testing.T) {
	r := newProdRig(t, "local", func(r *prodRig) { r.factory.takes = time.Hour })
	r.watchPairs()
	for r.factory.count("start_job") == 0 {
		r.pass(second)
	}
	acted := r.loop.Produce.Caller.Acted().UnixMilli()
	from := r.harness.site.count()
	r.factory.lose = "list_industry"
	r.loop.cargoRead = time.Time{}
	r.loop.hurry()
	r.pass(20 * second)
	if r.harness.site.count() == from {
		t.Fatal("no snapshot")
	}
	for _, s := range r.harness.site.posts[from:] {
		if s.IndustryAt == nil || *s.IndustryAt > acted || s.CargoAt == nil || *s.CargoAt > acted {
			t.Errorf("industry %v, cargo %v, the start at %d", s.IndustryAt, s.CargoAt, acted)
		}
	}
}
