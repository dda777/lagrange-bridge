package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
)

// The simulation drives the engine through whole goals in a game that loses
// answers, refuses, sleeps and is used by the pilot at the same time.
//
// By default it takes a few seconds: the first simSeedsShort seeds of each mode,
// always the same ones. All simSeeds of them, half a minute or more:
//
//	ENGINE_SIM=full go test ./internal/engine -run TestSimulation

const (
	simSeeds      = 150
	simSeedsShort = 12
	simGoals      = 2
	simRuns       = 30   // of every recipe, for every goal
	simFaulty     = 3000 // ticks of a goal with faults; then the game heals
	simHealed     = 6000 // ticks by which a goal must be reached then
)

var simRecipes = []string{"7", "8", "9"}

// simSeconds is the run time of the recipes. Jobs of the last one may take longer
// than the engine waits for a module that is out of sight.
var simSeconds = map[string]int{"7": 20, "8": 100, "9": 900}

type simMode struct {
	name     string
	late     time.Duration // a lost start may be executed that late
	holdFor  time.Duration
	restarts bool
	greedy   bool // the planner may ask for work already done
}

type simJob struct {
	id, recipe string
	runs       int
	end        time.Time
	mine       bool      // started_by_you
	pilot      bool      // not started by the engine
	sent       time.Time // when the engine asked for it
	givenUp    bool
	excused    bool // the engine may have its work done again
	unseen     bool // its start was lost, and then its module went away
}

type simModule struct {
	id     string
	job    *simJob
	hidden time.Time // not listed until then
	missed time.Time // the first reading without it, or the first unknown_module; zero if it is listed
	awayAt time.Time // when the engine last was not running, or not allowed here
}

type simLate struct {
	at, sent       time.Time
	module, recipe string
	runs           int
}

// simStats adds up over the seeds what has happened, to show that it did.
type simStats struct {
	starts, lostRun, lostNever, lateRun, lostCollects, refusals, busy  int
	crashes, restarts, jumps, outages, pilotJobs, orphans, ticks, done int
	vanished, gone, forfeited, flickers, longReady                     int
	unknownCollects, unknownStarts, lostAway, lostBack, lostForfeited  int
	longForfeited                                                      int // still running when the window from the first missing reading ended
}

type sim struct {
	t       *testing.T
	seed    int64
	mode    simMode
	rnd     *rand.Rand
	stats   *simStats
	engine  *Engine
	control Control
	saved   []byte
	feed    []Decision

	time    time.Time     // as it really passes
	offset  time.Duration // of the computer's clock
	faulty  bool
	outage  time.Time
	modules []*simModule
	cargo   map[string]int
	late    []simLate
	jobs    int

	want, need map[string]int // of the goal
	spent      map[string]int // runs of the engine's starts, for the goal
	givenUp    map[string]int // of them, those the engine cannot know about
	lost       map[string]int // runs in modules that went away, to be done again
	acted      time.Time      // when the last action ended
}

type simCrash struct{}

func (s *sim) Now() time.Time { return s.time.Add(s.offset) }

func (s *sim) fatalf(format string, args ...any) {
	s.t.Helper()
	last := s.feed[max(0, len(s.feed)-12):]
	s.t.Fatalf("seed %d: %s\nstate %s\nfeed %+v", s.seed, fmt.Sprintf(format, args...), s.saved, last)
}

// chance is true with probability p, but never once the game has healed.
func (s *sim) chance(p float64) bool { return s.rnd.Float64() < p && s.faulty }

func (s *sim) between(low, high int) time.Duration {
	return time.Duration(low+s.rnd.Intn(high-low)) * time.Second
}

func (s *sim) module(id string) *simModule {
	for _, m := range s.modules {
		if m.id == id {
			return m
		}
	}
	s.fatalf("no module %s", id)
	return nil
}

// takes is at most what list_recipes says.
func (s *sim) takes(recipe string, runs int) time.Duration {
	most := runs * simSeconds[recipe]
	return s.between(most/2, most+1)
}

func (s *sim) execute(m *simModule, recipe string, runs int, sent time.Time) string {
	s.checkHidden() // The tick of this start may have given up another job.
	s.jobs++
	m.job = &simJob{id: fmt.Sprint(5000 + s.jobs), recipe: recipe, runs: runs, end: s.time.Add(s.takes(recipe, runs)), mine: true, sent: sent}
	s.spent[recipe] += runs
	if need := s.need[recipe] + s.lost[recipe]; s.spent[recipe] > need && !s.mode.greedy {
		s.fatalf("%d runs of %s started, the goal needed %d", s.spent[recipe], recipe, need)
	}
	return m.job.id
}

// pass lets time go by and the starts that come late happen.
func (s *sim) pass(d time.Duration) {
	s.time = s.time.Add(d)
	s.late = slices.DeleteFunc(s.late, func(l simLate) bool {
		if l.at.After(s.time) {
			return false
		}
		if m := s.module(l.module); m.job == nil {
			s.stats.lateRun++
			s.execute(m, l.recipe, l.runs, l.sent)
		}
		return true
	})
}

func (s *sim) hidden(m *simModule) bool { return m.hidden.After(s.time) }

func (s *sim) jobJSON(j *simJob) string {
	if j == nil {
		return "null"
	}
	state, left := "running", j.end.Sub(s.time).Seconds()
	if left <= 0 {
		state, left = "ready", 0
	}
	return fmt.Sprintf(`{"job_id":%s,"recipe":"R%s","recipe_id":%s,"state":%q,"runs":%d.0,"seconds_left":%f,"started_by_you":%v}`, j.id, j.recipe, j.recipe, state, j.runs, left, j.mine)
}

func (s *sim) Call(_ context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	if err := allow.Check(command, args, true); err != nil {
		s.fatalf("the allow list refuses %s: %v", command, err)
	}
	class, _ := allow.ClassOf(command)
	if class == allow.Produce {
		if gap := s.time.Sub(s.acted); !s.acted.IsZero() && gap < TAct {
			s.fatalf("%s %v after the last action", command, gap)
		}
		if s.control.State != StateRunning {
			s.fatalf("%s while %s", command, s.control.State)
		}
		defer func() { s.acted = s.time }()
	}
	if raw, ok := args["module_id"]; ok && s.control.Excluded[string(raw)] && class == allow.Produce {
		s.fatalf("%s in the excluded module %s", command, raw)
	}
	if raw, ok := args["module_id"]; ok {
		m := s.module(string(raw))
		if !m.missed.IsZero() {
			s.fatalf("%s in module %s, which is not there", command, m.id)
		}
		if command != "list_recipes" && s.chance(0.03) {
			s.flicker(m)
		}
	}
	s.pass(s.between(0, 3))
	if s.time.Before(s.outage) || s.chance(0.02) {
		s.pass(s.between(5, 60))
		return gp.Reply{}, gp.ErrTimeout
	}
	raw, err := s.answer(command, args)
	return gp.Reply{Raw: json.RawMessage(raw)}, err
}

// flicker hides a module for one reading or a few, and now and then for longer
// than the engine waits.
func (s *sim) flicker(m *simModule) {
	s.stats.flickers++
	m.hidden = s.time.Add(s.between(4, 12))
	if s.rnd.Intn(3) == 0 {
		m.hidden = s.time.Add(s.between(12, 3000))
	}
}

func (s *sim) answer(command string, args map[string]json.RawMessage) (string, error) {
	if raw, ok := args["module_id"]; ok {
		if m := s.module(string(raw)); s.hidden(m) {
			switch command {
			case "collect_output":
				s.stats.unknownCollects++
			case "start_job":
				s.stats.unknownStarts++
			}
			m.missed = s.time
			return gameError("unknown_module", ""), nil
		}
	}
	switch command {
	case "list_industry":
		var rows []string
		for _, m := range s.modules {
			if s.hidden(m) {
				if m.missed.IsZero() {
					m.missed = s.time
				}
				continue
			}
			m.missed = time.Time{}
			rows = append(rows, fmt.Sprintf(`{"module_id":%s,"name":"Printer","online":%v,"job":%s}`, m.id, !s.chance(0.01), s.jobJSON(m.job)))
		}
		return `{"modules":[` + strings.Join(rows, ",") + `]}`, nil
	case "list_cargo":
		items := []string{}
		for _, recipe := range simRecipes {
			items = append(items, fmt.Sprintf(`{"recipe":%q,"quantity":%d}`, recipe, s.cargo[recipe]))
		}
		return `{"items":[` + strings.Join(items, ",") + `]}`, nil
	case "list_recipes":
		if s.chance(0.01) { // The pilot steps in while the engine looks around.
			s.control.State = StatePaused
		}
		if s.chance(0.01) {
			s.control.Excluded = map[string]bool{string(args["module_id"]): true}
		}
		covered := 100
		if s.chance(0.1) {
			covered = 0
		}
		return fmt.Sprintf(`{"recipes":[{"recipe_id":%s,"name":"R","max_runs":5,"runs_covered":%d,"run_seconds":%d.0,"inputs_per_run":[]}]}`, args["recipe_id"], covered, simSeconds[string(args["recipe_id"])]), nil
	case "stack_all":
		return `{}`, nil
	case "start_job":
		return s.start(string(args["module_id"]), string(args["recipe_id"]), atoi(args["runs"]), args["item_ids"] != nil)
	case "collect_output":
		return s.collect(string(args["module_id"]))
	}
	s.fatalf("unexpected %s", command)
	return "", nil
}

func (s *sim) start(id, recipe string, runs int, withItems bool) (string, error) {
	m := s.module(id)
	s.stats.starts++
	if m.job != nil {
		s.stats.busy++
		return gameError("busy", `,"job":`+s.jobJSON(m.job)), nil
	}
	refuse := func(reason, detail string) (string, error) {
		s.stats.refusals++
		return gameError(reason, detail), nil
	}
	switch {
	case runs < 1 || runs > 5:
		s.fatalf("%d runs asked for", runs)
	case s.chance(0.12):
		s.execute(m, recipe, runs, s.time)
		if s.mode.restarts && s.chance(0.2) {
			panic(simCrash{})
		}
		s.stats.lostRun++
		if s.chance(0.15) {
			s.flicker(m)
		}
		s.pass(s.between(5, 60))
		return "", gp.ErrTimeout
	case s.chance(0.12):
		if s.chance(0.15) {
			s.flicker(m)
		}
		if s.mode.late > 0 && s.chance(0.7) {
			s.late = append(s.late, simLate{s.time.Add(time.Duration(s.rnd.Int63n(int64(s.mode.late)))), s.time, id, recipe, runs})
			return "", gp.ErrOutcomeUnknown
		}
		s.stats.lostNever++
		s.pass(s.between(5, 60))
		return "", gp.ErrTimeout
	case s.chance(0.05):
		return refuse("missing_input", "")
	case withItems && s.chance(0.1):
		return refuse("not_an_input", "")
	case s.chance(0.03):
		return refuse("offline", "")
	case runs > 1 && s.chance(0.05):
		return refuse("too_many_runs", fmt.Sprintf(`,"max_runs":%d`, 1+s.rnd.Intn(runs-1)))
	case s.chance(0.02):
		return "", gp.ErrNotStarted
	}
	return fmt.Sprintf(`{"job_id":%s,"runs":%d.0}`, s.execute(m, recipe, runs, s.time), runs), nil
}

func (s *sim) collect(id string) (string, error) {
	m := s.module(id)
	if m.job == nil {
		return gameError("nothing_made", ""), nil
	}
	if m.job.pilot {
		s.fatalf("collected the pilot's job %+v", *m.job)
	}
	if m.job.end.After(s.time) {
		s.fatalf("collected a running job")
	}
	switch {
	case s.chance(0.1):
		s.stats.lostCollects++
		return "", gp.ErrTimeout
	case s.chance(0.05):
		return gameError("refused", `,"text":"DestinationFull"`), nil
	}
	s.cargo[m.job.recipe] += m.job.runs
	m.job = nil
	if s.chance(0.1) {
		s.stats.lostCollects++
		return "", gp.ErrTimeout
	}
	return `{"items":[]}`, nil
}

// Plan does what the site does: it plans what is in neither the cargo nor a job,
// for the modules it knows by name.
func (s *sim) Plan(_ context.Context, cargo, industry json.RawMessage) (Plan, error) {
	if s.chance(0.2) {
		s.pass(s.between(5, 60))
	}
	if s.chance(0.1) {
		return Plan{}, errors.New("down")
	}
	var have struct {
		Items []struct {
			Recipe   string
			Quantity int
		}
	}
	modules, err := parseModules(industry)
	if err = errors.Join(err, json.Unmarshal(cargo, &have)); err != nil {
		s.fatalf("the planner got %s and %s: %v", cargo, industry, err)
	}
	left := map[string]int{}
	for _, recipe := range simRecipes {
		left[recipe] = s.want[recipe]
	}
	for _, i := range have.Items {
		left[i.Recipe] -= i.Quantity
	}
	greedy := s.mode.greedy && s.chance(0.5)
	if greedy {
		for _, recipe := range simRecipes {
			left[recipe] = s.want[recipe]
		}
	}
	var known []string
	for _, m := range modules {
		if m.Job != nil && !greedy {
			left[m.Job.RecipeID] -= m.Job.Runs
		}
		if s.engine.allowed.bars(m.ID) && (m.Job == nil || m.Name != "") {
			s.fatalf("the planner is offered the excluded module %s", m.ID)
		}
		if m.Name != "" {
			known = append(known, m.ID)
		}
	}
	plan := Plan{Incomplete: len(known) == 0 || s.chance(0.1)}
	for _, recipe := range simRecipes {
		for runs := left[recipe]; runs > 0 && len(known) > 0; {
			n := 1 + s.rnd.Intn(runs)
			plan.Steps = append(plan.Steps, Step{ModuleID: known[s.rnd.Intn(len(known))], RecipeID: recipe, Runs: n, ItemIDs: []string{"720000000001"}})
			runs -= n
		}
	}
	return plan, nil
}

// boot starts the program, with what the last run of it has saved.
func (s *sim) boot() {
	s.engine = &Engine{GP: s, Planner: s, Clock: s,
		Emit:    func(d Decision) { s.feed = append(s.feed, d) },
		Control: func() Control { return s.control },
		Config: Config{HoldFor: s.mode.holdFor, Persist: func(state State) (err error) {
			if !s.mode.restarts && s.chance(0.02) {
				return errDown
			}
			s.saved, err = json.Marshal(state)
			return err
		}}}
	if s.saved != nil {
		var state State
		if err := json.Unmarshal(s.saved, &state); err != nil {
			s.fatalf("the saved state: %v", err)
		}
		s.engine.Restore(state)
	}
}

func (s *sim) tick() (reached bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(simCrash); !ok {
				panic(r)
			}
			s.stats.crashes++
			s.pass(s.between(20, 4000))
			s.boot()
		}
	}()
	s.stats.ticks++
	reached, _ = s.engine.Tick(context.Background())
	s.checkOwn()
	s.checkHidden()
	state := s.engine.Snapshot()
	for _, recipe := range simRecipes {
		if known := s.spent[recipe] - s.givenUp[recipe]; known > state.Budget[recipe] {
			s.fatalf("%d runs of %s started, the budget is %d", known, recipe, state.Budget[recipe])
		}
	}
	return reached
}

// disturb is what happens between two ticks.
func (s *sim) disturb() {
	if s.chance(0.004) {
		s.control.Excluded = map[string]bool{s.modules[s.rnd.Intn(len(s.modules))].id: true}
	}
	if s.chance(0.02) {
		s.control.Excluded = nil
	}
	if s.chance(0.006) {
		s.control.State = []string{StatePaused, StateIdle}[s.rnd.Intn(2)]
	}
	if s.chance(0.05) {
		s.control.State = StateRunning
	}
	if s.chance(0.002) {
		s.control.Resume++
	}
	if s.chance(0.002) {
		s.stats.outages++
		s.outage = s.time.Add(s.between(60, 600))
	}
	if s.chance(0.001) { // The computer sleeps.
		s.stats.jumps++
		s.pass(s.between(660, 9*3600))
	}
	if s.chance(0.001) { // The clock is set back.
		s.stats.jumps++
		s.offset -= s.between(1, 3600)
	}
	if s.mode.restarts && s.chance(0.005) {
		s.stats.restarts++
		s.pass(s.between(20, 4000))
		s.boot()
	}
	away := 0
	for _, m := range s.modules {
		if s.hidden(m) {
			away++
		}
	}
	for _, m := range s.modules {
		if !s.hidden(m) && away < 2 && s.chance(0.001) {
			away++
			s.stats.vanished++
			m.hidden = s.time.Add(s.between(5, 2*3600))
			if s.rnd.Intn(4) == 0 {
				s.stats.gone++
				m.hidden = s.time.Add(100 * 365 * 24 * time.Hour)
			}
		}
		longReady := m.job != nil && !m.job.pilot && s.time.Sub(m.job.end) > DefaultOutOfSightFor
		if !s.hidden(m) && (s.chance(0.002) || longReady && s.chance(0.1)) {
			s.flicker(m)
			if longReady {
				s.stats.longReady++
			}
		}
		if s.control.State != StateRunning || s.control.Excluded[m.id] {
			m.awayAt = s.time
		}
		switch {
		case m.job == nil && s.chance(0.002):
			s.stats.pilotJobs++
			s.jobs++
			m.job = &simJob{id: fmt.Sprint(5000 + s.jobs), recipe: "99", runs: 1 + s.rnd.Intn(5), end: s.time.Add(s.between(5, 600)), mine: true, pilot: true}
			if s.rnd.Intn(2) == 0 {
				m.job.recipe, m.job.mine = simRecipes[0], false
			}
		case m.job != nil && m.job.pilot && s.rnd.Intn(100) == 0 && !m.job.end.After(s.time):
			s.cargo[m.job.recipe] += m.job.runs
			m.job = nil
		}
	}
}

// checkOwn fails if the engine does not know its own job in a reading although it
// had been running, and allowed in the module, since the start. A lost start in a
// module that went away is excused.
func (s *sim) checkOwn() {
	for _, m := range s.modules {
		if m.job == nil || m.job.pilot || m.job.givenUp || s.engine.seen[m.id].ID != m.job.id || s.engine.own[m.id] == m.job.id {
			continue
		}
		if m.awayAt.Before(m.job.sent) && !m.job.excused {
			s.fatalf("job %+v in module %s was given up", *m.job, m.id)
		}
		m.job.givenUp = true
		s.givenUp[m.job.recipe] += m.job.runs
	}
}

// checkHidden fails if the engine forgets its job, or a lost start that has
// become one, in a module that is not there before the window is over.
// Afterwards the work may be done again.
func (s *sim) checkHidden() {
	for _, m := range s.modules {
		if m.job != nil && m.job.unseen && m.missed.IsZero() {
			m.job.unseen = false
			if s.engine.own[m.id] == m.job.id {
				s.stats.lostBack++
			}
		}
		if m.missed.IsZero() || m.job == nil || m.job.pilot || m.job.excused {
			continue
		}
		known, ok := s.engine.jobs[m.id]
		if ok = ok && known.JobID == m.job.id; ok && !known.GivenUp {
			continue
		}
		lost := slices.ContainsFunc(s.engine.unconfirmed[m.id], func(a Attempt) bool {
			return a.Lost && a.RecipeID == m.job.recipe && a.Runs == m.job.runs
		})
		if !ok && lost {
			if !m.job.unseen {
				m.job.unseen = true
				s.stats.lostAway++
			}
			continue
		}
		// The engine's now is the start of a tick, the calls in it take time. The
		// finish time is saved to the minute.
		window := DefaultOutOfSightFor - Tick
		early := s.time.Sub(m.missed) < window || s.time.Before(m.job.end) || ok && s.time.Sub(m.job.end) < window-dueDrift
		if !m.job.givenUp && early {
			s.fatalf("job %+v in module %s, missing since %v, was given up too early: %+v", *m.job, m.id, m.missed, known)
		}
		if m.job.end.Sub(m.missed) > DefaultOutOfSightFor {
			s.stats.longForfeited++
		}
		if !ok && s.engine.own[m.id] == m.job.id {
			s.fatalf("job %+v in the hidden module %s is not kept", *m.job, m.id)
		}
		m.job.excused = true
		if m.job.unseen {
			s.stats.lostForfeited++
		}
		if !ok && !m.job.givenUp {
			m.job.givenUp = true
			s.givenUp[m.job.recipe] += m.job.runs
		}
		s.stats.forfeited++
		s.lost[m.job.recipe] += m.job.runs
	}
}

// rescue is the pilot collecting a job of the engine that the engine has given
// up. It must have told so.
func (s *sim) rescue() {
	for _, m := range s.modules {
		if m.job == nil || m.job.pilot || s.hidden(m) || s.time.Sub(m.job.end) < time.Hour {
			continue
		}
		// It is the engine's turn: it has not read the module since it came back,
		// or it has recognized the job and will collect it.
		if !m.missed.IsZero() || s.engine.own[m.id] == m.job.id {
			continue
		}
		if !slices.ContainsFunc(s.feed, func(d Decision) bool { return d.Kind == ForeignJob && d.ModuleID == m.id }) {
			s.fatalf("job %+v is left in module %s without a word", *m.job, m.id)
		}
		s.stats.orphans++
		s.cargo[m.job.recipe] += m.job.runs
		m.job = nil
	}
}

func (s *sim) goal(n int) {
	s.need, s.spent, s.givenUp, s.lost = map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	for _, recipe := range simRecipes {
		s.want[recipe] += simRuns
		s.need[recipe] = max(0, s.want[recipe]-s.cargo[recipe])
	}
	for _, m := range s.modules {
		// The planner stops counting on a job of the pilot whose module goes away.
		if m.job != nil && !m.job.excused && !m.job.pilot {
			s.need[m.job.recipe] = max(0, s.need[m.job.recipe]-m.job.runs)
		}
	}
	s.control.Goal = fmt.Sprint("goal ", n)
	s.faulty = true
	for i := range simFaulty + simHealed {
		if i == simFaulty {
			s.faulty, s.outage = false, time.Time{}
			s.control = Control{State: StateRunning, Goal: s.control.Goal, Resume: s.control.Resume + 1}
		}
		s.pass(Tick)
		s.disturb()
		if !s.faulty {
			s.rescue()
			// Work that is lost with a module may need more than the budget.
			if i%500 == 0 {
				s.control.Resume++
			}
		}
		if s.tick() {
			s.stats.done++
			for _, recipe := range simRecipes {
				if s.cargo[recipe] < s.want[recipe] {
					s.fatalf("done with %d of %d of %s", s.cargo[recipe], s.want[recipe], recipe)
				}
			}
			return
		}
	}
	s.fatalf("goal %d is not reached: cargo %v of %v", n, s.cargo, s.want)
}

func TestSimulation(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	seeds := simSeedsShort
	if os.Getenv("ENGINE_SIM") == "full" {
		seeds = simSeeds
	}
	for _, mode := range []simMode{
		{name: "local"},
		{name: "local with restarts", restarts: true},
		{name: "greedy planner", restarts: true, greedy: true},
		{name: "server", late: 90 * time.Second, holdFor: DefaultUnconfirmedFor},
		{name: "server with restarts", late: 90 * time.Second, holdFor: DefaultUnconfirmedFor, restarts: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			stats := &simStats{}
			for seed := range int64(seeds) {
				s := &sim{t: t, seed: seed, mode: mode, rnd: rand.New(rand.NewSource(seed)), stats: stats,
					time: time.Unix(1_700_000_000, 0), control: Control{State: StateRunning, Goal: "goal"},
					modules: []*simModule{{id: "1"}, {id: "2"}, {id: "3"}, {id: "4"}},
					cargo:   map[string]int{}, want: map[string]int{}}
				s.boot()
				for n := range simGoals {
					s.goal(n)
				}
			}
			t.Logf("%d goals: %+v", seeds*simGoals, *stats)
		})
	}
}
