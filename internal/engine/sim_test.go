package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/allow"
	"github.com/dda777/lagrange-bridge/internal/gp"
)

// The simulation drives the engine through whole goals in a game that loses
// answers, refuses, sleeps, has its hold full for hours and is used by the pilot at the same time: the pilot
// starts the same recipes by hand, boards another ship, changes the goal and the
// allowed modules, and leaves for days. Readings may lack a job or be late.
//
// It runs a few seeds of every mode. The environment variable ENGINE_SIM_FULL=1
// makes it run all of them:
//
//	ENGINE_SIM_FULL=1 go test ./internal/engine/ -run Sim
//
// ENGINE_SIM_RANDOM=500 adds that many random seeds to every mode.

const (
	simSeeds  = 12
	simFull   = 150
	simGoals  = 2
	simRuns   = 30    // of every recipe, for every goal
	simFaulty = 3000  // ticks of a goal with faults; then the game heals
	simCalls  = 45    // in a minute with one action in a tick: 9 ticks, each with a reading, 3 checks and an action
	simRounds = 90    // in a minute with rounds, and few calls that take no time at all
	simHealed = 12000 // ticks by which a goal must be reached then: one module may be all that is left
)

var simRecipes = []string{"7", "8", "9"}

// Refining, in the modes that have it. One run of simRefine takes simPerRun units of ore
// out of the cargo when it starts; the goal is that no more than simKeep of them, and what
// is short of a run, are left. The pilot digs and drops ore meanwhile.
const (
	simRefine  = "20"
	simOre     = "ore"
	simPerRun  = 10
	simBatch   = 2   // runs in a job
	simDug     = 200 // units, for every goal
	simOreWait = TReplan + 2*maxGap
)

// simNeeds is the room in m3 the game asks for when it refuses a collect.
const simNeeds = 128

// simSeconds is the run time of the recipes. Jobs of the last one may take longer
// than the engine waits for a module that is out of sight.
var simSeconds = map[string]int{"7": 20, "8": 100, "9": 900, simRefine: 6}

type simMode struct {
	name     string
	late     time.Duration // a lost start may be executed that late
	holdFor  time.Duration
	restarts bool
	greedy   bool // the planner may ask for work already done
	ships    bool // the pilot has two ships
	refine   bool // the goal has ore to refine, too
	busy     bool // ten modules, much ore and little trouble: long rounds
}

// simActions is Config.ActionsPerTick by seed: most seeds have the default, and every mode
// has some with the single action of old.
var simActions = []int64{0, 0, 3, 1, 0, MaxActionsPerTick}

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
	lost       bool // its start brought no answer
	late       bool // and it was executed later
	claimed    bool // a job of the pilot that the engine may take for its own
	paused     bool
	left       time.Duration // while paused
	// As the last reading showed it, or the start.
	read, readPaused bool
	// met: a reading has shown it since its module was back, with the engine allowed there.
	met     bool
	readEnd time.Time
	// told: the engine knows of it from a reading, or from a busy reply, and
	// must count on it; once: it was told. inPlan: the last plan did. fresh: started
	// after that plan.
	told, once, inPlan, fresh bool
}

// known reports whether the job is not finished, as far as the engine may know.
func (j *simJob) known(at time.Time) bool { return !j.readPaused && at.Before(j.readEnd) }

type simModule struct {
	id     string
	job    *simJob
	hidden time.Time // not listed until then
	missed time.Time // the first reading without it, or the first unknown_module; zero if it is listed
	awayAt time.Time // when the engine last was not running, or not allowed here
	ship   int
	blank  int  // so many readings more list it without its job
	shown  bool // a reading has shown its job since the last blank one
	starts []simLost
	// acted is when the engine last did something here; shows is when the last reading that
	// listed the module began.
	acted, shows time.Time
}

// simLost is a start without an answer.
type simLost struct {
	recipe string
	runs   int
	sent   time.Time
	at     time.Time // the same by the computer's clock, and never later than that
	missed time.Time // the last time since then that its module went missing
	// The engine was kept from working in the module since: a later job may be the
	// pilot's. While the module is missing that waits until it is back.
	byHand, byHandLater bool
	free                int  // readings in a row that show the module free
	seenFree            bool // GoneAfter of them, once
}

type simLate struct {
	at, sent       time.Time
	module, recipe string
	runs           int
}

// simTry is the last collect of a job that did not fit.
type simTry struct {
	changes, presses int
	at               time.Time
}

// simStats adds up over the seeds what has happened, to show that it did.
type simStats struct {
	starts, lostRun, lostNever, lateRun, lostCollects, refusals, busy       int
	crashes, restarts, jumps, outages, pilotJobs, orphans, ticks, done      int
	vanished, gone, forfeited, flickers, longReady                          int
	unknownCollects, unknownStarts, lostAway, lostBack, lostForfeited       int
	longForfeited                                                           int // still running when the window from the first missing reading ended
	handMade, claimed, blanks, lostBlanks, lags, pauses, naps, goals        int
	swaps, approved, held, stops, stopsOver, unknownOutputs, callsInAMinute int
	barredLate, foreignAway, foreignBlanks, corrected, overBlanks, released int
	refined, refineLost, dug, dropped, droppedAfter, tooLate                int
	fullHolds, noRoom, roomMade, fullHours, emptied, lateTries              int
	// Of ticks with more than one action: how many there were, those that ended without what
	// was left to do, those after a word of the pilot, and the most actions of one.
	rounds, cut, stopped, longest int
	lagging                       int // checks that did not know of the last start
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

	keep int // units of ore
	// looked: the engine was told how much ore there is, and has not started since.
	looked bool
	oreAt  time.Time // when the pilot last changed the ore by hand
	// late ore: list_recipes does not know before oreLate that the last start took oreTaken.
	oreLate  time.Time
	oreTaken int

	// The round: its actions, by kind and module, and when it began.
	round   *round
	inRound map[string]bool
	began   time.Time
	counted time.Time // the last reading that counted for GoneAfter

	want, need map[string]int // of the goal
	spent      map[string]int // runs of the engine's starts, for the goal
	givenUp    map[string]int // of them, those the engine cannot know about
	lost       map[string]int // runs in modules that went away, to be done again
	planned    map[string]int // runs in the last plan
	ran        map[string]int // of them, started since
	acted      time.Time      // when the last action ended

	stops    map[string]bool // announced and not over
	presses  int             // of the pilot asking to go on
	checks   int             // list_recipes in this tick
	calls    []time.Time     // in the last minute
	goalID   string
	goalAt   time.Time
	unread   bool      // no reading since the program was started
	gapAt    time.Time // the last restart, sleep, outage or late reading
	readAt   time.Time // the last reading that arrived
	lagUntil time.Time // list_cargo does not know of the last collect before
	lagged   simLate

	// The hold. While it is full no output fits, and changes counts how often there was more
	// room than before. tried holds, by job, what changes and presses were at its last collect.
	room      [2]float64 // free, in two containers
	fullUntil time.Time
	changes   int
	tried     map[string]simTry
	// blind: so many readings of the cargo get no answer. wide: the last one that did has
	// shown an empty hold, and no collect was refused since.
	blind int
	wide  bool

	heldAt time.Time            // the last check of held, with a reading
	held   map[string]time.Time // recipe and module -> since when the one waits and the other is free

	// Ships. home is where the pilot let the engine work, as the readings and the
	// control tell it.
	ship, home, oldHome int
	cargos              [2]map[string]int
	away                bool
	moved               bool   // home has changed in this tick
	awayKey             string // what the pilot had asked for when the engine left home
	toldGoal            string // the last goal the engine was told: it may come late
	leftKey             string // the same, as the engine tells its home by the modules
}

// full tells whether nothing fits into the hold.
func (s *sim) full() bool { return s.time.Before(s.fullUntil) }

// checkRoom fails if a job goes on waiting for room after the engine was shown an empty hold.
func (s *sim) checkRoom() {
	for id, n := range s.engine.noRoom {
		if s.wide && !n.Again && n.Apart < maxApart {
			s.fatalf("the job in module %s waits for room, and the hold is empty: %+v", id, n)
		}
	}
}

// moveCargo is what the pilot and the ship do to the room in the hold.
func (s *sim) moveCargo() {
	switch {
	case !s.full() && s.room[0] < simNeeds: // It is over, or the pilot has made room at last.
		s.changes++
		s.room = [2]float64{400, 400}
	case !s.full() && !s.chance(0.004):
	case !s.full():
		s.stats.fullHolds++
		long := s.between(300, 10*3600)
		s.stats.fullHours += int(long.Hours())
		s.fullUntil, s.room = s.time.Add(long), [2]float64{50, 20}
	case !s.faulty:
		s.fullUntil = s.time
	case s.chance(0.1): // The ship uses something up: not worth a collect.
		s.room[1] = 20 + 0.4*s.rnd.Float64()
	case s.chance(0.01):
		s.room[0] = max(1, s.room[0]-10*s.rnd.Float64())
	case s.chance(0.01): // Some room, and still too little.
		s.stats.roomMade++
		s.changes++
		s.room[0] += 1 + s.rnd.Float64()
	}
}

// recipes are those of the goal.
func (s *sim) recipes() []string {
	if s.mode.refine {
		return append(slices.Clone(simRecipes), simRefine)
	}
	return simRecipes
}

func (s *sim) most(recipe string) int {
	if recipe == simRefine {
		return simBatch
	}
	return 5
}

// use takes the ore of a job out of the cargo of the module's ship, if there is enough.
func (s *sim) use(m *simModule, recipe string, runs int) bool {
	cargo := s.cargos[m.ship]
	if recipe != simRefine {
		return true
	}
	if cargo[simOre] < runs*simPerRun {
		return false
	}
	cargo[simOre] -= runs * simPerRun
	s.looked = false
	s.oreLate, s.oreTaken = time.Time{}, runs*simPerRun
	if s.rnd.Intn(3) == 0 {
		s.oreLate = s.time.Add(s.between(1, 12))
	}
	return true
}

// oreByHand is the pilot digging ore, or dropping some.
func (s *sim) oreByHand() {
	if !s.mode.refine {
		return
	}
	n := 1 + s.rnd.Intn(60)
	switch {
	case s.looked && s.chance(0.5):
		s.stats.droppedAfter++
		n = -max(0, s.cargo[simOre]-s.keep-s.rnd.Intn(simPerRun)) // Not even one run is left.
	case s.chance(0.02):
		s.stats.dug++
	case s.chance(0.03):
		s.stats.dropped++
		n = -min(n, s.cargo[simOre])
	default:
		return
	}
	s.cargo[simOre] += n
	s.oreAt, s.looked = s.time, false
}

// approval changes when the pilot asks to go on or changes the goal.
func (s *sim) approval() string { return fmt.Sprint(s.toldGoal, " ", s.presses) }

// arrive follows a reading that has modules, or none.
func (s *sim) arrive(listed bool) {
	switch {
	case s.home < 0 && !listed: // Nothing was ever listed.
	case listed && s.home < 0:
		s.home = s.ship
	case listed && s.ship == s.home:
		s.away = false
	case !s.away:
		s.away, s.awayKey = true, s.approval()
		if s.engine.away { // It waits already: of the old ship other modules were listed than before.
			s.awayKey = s.leftKey
		}
	case listed && s.awayKey != s.approval():
		s.stats.approved++
		s.away, s.oldHome, s.home, s.moved = false, s.home, s.ship, true
		for _, recipe := range simRecipes { // All that this ship lacks may be made.
			s.lost[recipe] += max(0, s.want[recipe]-s.cargo[recipe])
		}
	}
}

// resume at home ends the wait for the jobs in the other ship that are not known as
// ours, until they are seen again. Those of this ship must be counted on all the same.
func (s *sim) resume() {
	s.control.Resume++
	s.presses++
	for _, m := range s.modules {
		if j := m.job; j != nil && j.told && s.home >= 0 && !s.away && m.ship != s.home && s.engine.own[m.id] != j.id {
			j.told = false
			s.stats.released++
		}
	}
}

// checkRate fails if the engine calls the game too often.
func (s *sim) checkRate(command string) {
	if r := s.engine.round; r != nil && r != s.round {
		s.newRound()
	}
	if command == "list_recipes" {
		s.checks++
	}
	s.calls = append(s.calls, s.time)
	s.calls = slices.DeleteFunc(s.calls, func(at time.Time) bool { return s.time.Sub(at) >= time.Minute })
	s.stats.callsInAMinute = max(s.stats.callsInAMinute, len(s.calls))
	most, inTick := simCalls, s.maxChecks()
	if s.perTick() != 1 {
		most, inTick = simRounds, s.maxChecks()+len(s.inRound)
	}
	if s.checks > inTick || len(s.calls) > most {
		s.fatalf("%d checks in a tick and %d calls in a minute", s.checks, len(s.calls))
	}
}

func (s *sim) newRound() {
	s.round, s.inRound, s.began, s.checks = s.engine.round, map[string]bool{}, s.time, 0
}

func (s *sim) maxChecks() int { return 1 + int(s.seed%3) }

func (s *sim) perTick() int { return int(simActions[s.seed%int64(len(simActions))]) }

// checkPace fails if an action comes too soon, or is one too many for the round, or relies
// on a reading that is too old for it.
func (s *sim) checkPace(command, id string) {
	gap := s.time.Sub(s.acted)
	if s.perTick() == 1 {
		if !s.acted.IsZero() && gap < TAct {
			s.fatalf("%s %v after the last action", command, gap)
		}
		return
	}
	if !s.acted.IsZero() && gap < DefaultActionPause {
		s.fatalf("%s %v after the last action", command, gap)
	}
	if id == "" {
		return
	}
	limit := 2 * len(s.modules)
	if n := s.perTick(); n > 0 {
		limit = n
	}
	key := command + " " + id
	if s.inRound[key] || len(s.inRound) >= min(limit, MaxActionsPerTick) {
		s.fatalf("%s is one too many after %v", key, s.inRound)
	}
	m := s.module(id)
	if !m.acted.IsZero() && !m.shows.After(m.acted) {
		s.fatalf("%s relies on a reading from before the last action there", key)
	}
	// The checks before a start take some time, and the tick begins with them.
	if age := s.time.Sub(m.shows); age > readingFor+time.Minute || s.engine.tickAt.Add(-s.offset).Sub(m.shows) > readingFor {
		s.fatalf("%s relies on a reading that is %v old", key, age)
	}
	if s.engine.tickAt.Add(-s.offset).Sub(s.began) > roundFor {
		s.fatalf("%s in a round that began at %v", key, s.began)
	}
	s.inRound[key] = true
}

// counts tells whether the reading of this tick counts for GoneAfter.
func (s *sim) counts() bool {
	if s.perTick() == 1 {
		return true
	}
	now := s.engine.tickAt
	if now.Before(s.counted) || now.Sub(s.counted) >= Tick {
		s.counted = now
		return true
	}
	return false
}

func (s *sim) lose(m *simModule, recipe string, runs int) {
	m.starts = append(m.starts, simLost{recipe: recipe, runs: runs, sent: s.time, at: s.Now()})
}

// checkClaim fails if the engine takes a job of the pilot for its own without a
// lost start that may have made it.
func (s *sim) checkClaim(m *simModule) {
	if m.job.claimed {
		return
	}
	const slack = 2 * time.Minute
	for _, l := range m.starts {
		limit := DefaultUnconfirmedFor
		switch {
		case l.byHand: // No gap excuses it.
		case l.seenFree:
			limit += TCalmMax
		case s.gapAt.After(l.sent):
			limit = restoredFor
		}
		if !l.missed.IsZero() && !l.byHand && !l.seenFree {
			limit = max(limit, l.missed.Sub(l.sent)+DefaultOutOfSightFor+time.Duration(l.runs*simSeconds[l.recipe])*time.Second)
		}
		if l.recipe == m.job.recipe && l.runs >= m.job.runs && s.Now().Sub(l.at) <= limit+slack {
			m.job.claimed = true
			m.starts = nil
			s.stats.claimed++
			return
		}
	}
	s.fatalf("the engine took the pilot's job %+v in module %s, lost starts %+v", *m.job, m.id, m.starts)
}

// standAside follows the ticks in which the engine must keep out of modules.
func (s *sim) standAside() {
	for _, m := range s.modules {
		if s.unread || s.control.State == StateRunning && !s.control.bars(m.id) {
			continue
		}
		for i := range m.starts {
			m.starts[i].byHand = m.starts[i].byHand || m.missed.IsZero()
			m.starts[i].byHandLater = !m.missed.IsZero()
		}
	}
}

// follow brings the lost starts up to date after a tick.
func (m *simModule) follow() {
	for i := range m.starts {
		l := &m.starts[i]
		if !m.missed.IsZero() {
			l.missed, l.free = m.missed, 0
			continue
		}
		l.byHand, l.byHandLater = l.byHand || l.byHandLater, false
	}
}

// setBack does to the lost starts what the engine does after the clock was set back:
// how old they are is not known any more, only that they were not made later.
func (s *sim) setBack() {
	for _, m := range s.modules {
		for i := range m.starts {
			if now := s.Now(); m.starts[i].at.After(now) {
				m.starts[i].at = now
			}
		}
	}
}

// recount makes the engine count the free readings anew.
func (s *sim) recount() {
	for _, m := range s.modules {
		for i := range m.starts {
			m.starts[i].free = 0
		}
	}
}

// readFree counts a reading without a job in m. Those that lack a job the engine knows of
// say nothing about a lost start, until it takes that job for gone.
func (s *sim) readFree(m *simModule, counts bool) {
	if !counts {
		return
	}
	if known, ok := s.engine.jobs[m.id]; ok && !known.GivenUp && s.engine.lacking[m.id] < DefaultGoneAfter-1 {
		return
	}
	for i := range m.starts {
		l := &m.starts[i]
		// The engine counts from the end of the call, which may take a minute.
		if s.mode.holdFor == 0 || s.Now().Sub(l.at) > s.mode.holdFor+75*time.Second {
			l.free++
			l.seenFree = l.seenFree || l.free >= DefaultGoneAfter
		}
	}
}

func (s *sim) checkClaims() {
	for _, m := range s.modules {
		if m.job != nil && m.job.pilot && s.engine.own[m.id] == m.job.id {
			s.checkClaim(m)
		}
	}
}

// byHand is the pilot starting a job.
func (s *sim) byHand(m *simModule, recipe string, runs int, mine bool) {
	if !s.use(m, recipe, runs) {
		return
	}
	if recipe == simRefine {
		s.oreAt = s.time
	}
	s.stats.pilotJobs++
	s.jobs++
	m.job = &simJob{id: fmt.Sprint(5000 + s.jobs), recipe: recipe, runs: runs, end: s.time.Add(s.between(5, 600)), mine: mine, pilot: true}
	m.blank, m.shown = 0, true // What was left of the last job's blank readings is not its.
}

// sameByHand starts what the engine might have started, too.
func (s *sim) sameByHand(m *simModule) {
	s.stats.handMade++
	recipe, runs := simRecipes[s.rnd.Intn(len(simRecipes))], 1+s.rnd.Intn(5)
	if n := len(m.starts); n > 0 {
		recipe, runs = m.starts[n-1].recipe, 1+s.rnd.Intn(m.starts[n-1].runs)
	}
	s.byHand(m, recipe, runs, true)
}

// lacks decides whether a reading lists the module without its job, whoever started
// it, whether the job runs, is paused or finished. Never more than two in a row do:
// GoneAfter prove that it is not there, or that a lost start has not made it. back:
// there was no reading of the module just before, and more often then they lack it.
func (s *sim) lacks(m *simModule, back bool) bool {
	j := m.job
	p := 0.01
	if back || !j.read {
		p = 0.1
	}
	if m.blank == 0 && m.shown && s.chance(p) {
		m.blank, m.shown = 1+s.rnd.Intn(2), false
	}
	if m.blank == 0 {
		return false
	}
	m.blank--
	s.stats.blanks++
	if j.paused || !j.end.After(s.time) {
		s.stats.overBlanks++
	}
	if j.lost && !j.read {
		s.stats.lostBlanks++
	}
	if j.told && s.engine.own[m.id] != j.id {
		s.stats.foreignBlanks++
	}
	return true
}

// forget ends what the engine must know of the jobs in modules that are out of sight,
// a little before the engine may give them up: finish times are saved to the minute.
func (s *sim) forget() {
	for _, m := range s.modules {
		if m.job == nil || m.missed.IsZero() {
			continue
		}
		end := m.missed
		if !m.job.readPaused && m.job.readEnd.After(end) {
			end = m.job.readEnd
		}
		if s.time.Sub(end) > DefaultOutOfSightFor-Tick-dueDrift {
			m.job.told = false
		}
	}
}

// checkKnown fails if the planner is not told of a job the engine knows of, whoever
// started it and whether a reading shows it now or not.
func (s *sim) checkKnown(modules []module) {
	s.forget() // The calls of this tick took time.
	for _, m := range s.modules {
		if m.job == nil {
			continue
		}
		i := slices.IndexFunc(modules, func(p module) bool { return p.ID == m.id && p.Job != nil && p.Job.ID == m.job.id })
		if m.job.told && i < 0 {
			s.fatalf("the plan does not count on job %+v in module %s, missing since %v", *m.job, m.id, m.missed)
		}
		if m.job.told && !m.missed.IsZero() && s.engine.own[m.id] != m.job.id {
			s.stats.foreignAway++
		}
		m.job.inPlan = i >= 0 && strings.Contains(string(modules[i].entry), `"type_id":`)
		m.job.fresh = false
	}
}

// learned adds up the runs of a recipe in jobs the engine has learned of since the plan
// was made. A job of unknown output is left out until a reading shows it: its recipe
// is held.
func (s *sim) learned(recipe string) (runs int) {
	for _, m := range s.modules {
		if j := m.job; j != nil && j.told && !j.inPlan && !j.fresh && j.recipe == recipe {
			if _, held := s.engine.uncounted[m.id]; !held {
				runs += j.runs
			}
		}
	}
	return runs
}

// checkPlanned fails if a start, or the work that is left after a tick, and what the
// engine has learned of are more than the plan.
func (s *sim) checkPlanned(recipe string) {
	s.forget()
	learned := s.learned(recipe)
	if s.ran[recipe]+learned > s.planned[recipe] {
		s.fatalf("%d runs of %s started and %d found, the plan had %d", s.ran[recipe], recipe, learned, s.planned[recipe])
	}
}

func (s *sim) checkLeft() {
	for _, recipe := range s.recipes() {
		left, learned := 0, s.learned(recipe)
		for _, step := range s.engine.steps {
			if step.RecipeID == recipe {
				left += step.left
			}
		}
		if left > 0 && learned > 0 {
			s.stats.corrected++
			if left+learned > s.planned[recipe] {
				s.fatalf("%d runs of %s are left and %d found, the plan had %d", left, recipe, learned, s.planned[recipe])
			}
		}
	}
}

// checkHeld fails if a recipe waits although a module is free for it, and the
// pilot is not told.
func (s *sim) checkHeld() {
	e, now := s.engine, s.Now()
	if !e.lastRead.Equal(e.tickAt) {
		return // Nothing is told without a reading.
	}
	if s.time.Sub(s.heldAt) > 2*time.Minute {
		s.held = nil // Nobody was there to tell.
	}
	s.heldAt = s.time
	waiting := map[string]time.Time{}
	if s.control.State == StateRunning && s.control.Goal != "" && !e.away && !e.gaveUp && e.fresh(now) && !e.stopped("start_job", now) {
		for _, step := range e.steps {
			m := s.module(step.ModuleID)
			if _, busy := e.seen[m.id]; busy || step.left < 1 || !m.missed.IsZero() || s.control.bars(m.id) || !e.held(step.RecipeID, now) {
				continue
			}
			key := step.RecipeID + " in " + m.id
			since, ok := s.held[key]
			if !ok {
				since = s.time
			}
			waiting[key] = since
			if s.time.Sub(since) > TAlert+time.Minute {
				s.stats.held++
				if at, told := e.alerted["held:"+step.RecipeID]; !told || now.Sub(at) > TAlert+2*time.Minute {
					s.fatalf("%s has waited since %v without a word", key, since)
				}
			}
		}
	}
	s.held = waiting
}

type simCrash struct{}

func (s *sim) Now() time.Time { return s.time.Add(s.offset) }

func (s *sim) fatalf(format string, args ...any) {
	s.t.Helper()
	var last strings.Builder
	for _, d := range s.feed[max(0, len(s.feed)-25):] {
		fmt.Fprintf(&last, "\n%s %s %s %s x%d %s", d.At.Format("02 15:04:05"), d.Kind, d.ModuleID, d.Recipe, d.Runs, d.Text)
	}
	s.t.Fatalf("seed %d, %s: %s\nstate %s\nfeed%s", s.seed, s.Now().Format("02 15:04:05"), fmt.Sprintf(format, args...), s.saved, last.String())
}

// chance is true with probability p, but never once the game has healed.
func (s *sim) chance(p float64) bool {
	if s.mode.busy {
		p /= 5
	}
	return s.rnd.Float64() < p && s.faulty
}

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
	s.checkHidden(recipe) // The tick of this start may have given up another job.
	if recipe == simRefine {
		s.stats.refined++
		if left := s.cargos[m.ship][simOre]; left < s.keep && (sent.Equal(s.time) || s.oreAt.Before(sent)) {
			s.fatalf("%d runs refined, %d units of ore are left and not %d", runs, left, s.keep)
		}
	}
	s.jobs++
	m.job = &simJob{id: fmt.Sprint(5000 + s.jobs), recipe: recipe, runs: runs, end: s.time.Add(s.takes(recipe, runs)), mine: true, sent: sent}
	m.job.readEnd = m.job.end
	m.blank, m.shown = 0, true // What was left of the last job's blank readings is not its.
	s.ran[recipe] += runs
	if sent.Equal(s.time) { // Not a late one.
		s.checkPlanned(recipe)
	}
	m.job.fresh = true
	s.spent[recipe] += runs
	if sent.Before(s.goalAt) { // The engine counts it for the new goal only if it learns of it.
		s.givenUp[recipe] += runs
	}
	if need := s.need[recipe] + s.lost[recipe]; s.spent[recipe] > need && !s.mode.greedy && recipe != simRefine {
		s.fatalf("%d runs of %s started, the goal needed %d and %d for lost work", s.spent[recipe], recipe, s.need[recipe], s.lost[recipe])
	}
	return m.job.id
}

// pass lets time go by and the starts that come late happen.
func (s *sim) pass(d time.Duration) {
	end := s.time.Add(d)
	defer func() { s.time = end }()
	s.late = slices.DeleteFunc(s.late, func(l simLate) bool {
		if l.at.After(end) {
			return false
		}
		s.time = l.at
		if m := s.module(l.module); m.job == nil {
			if !s.use(m, l.recipe, l.runs) {
				s.stats.tooLate++
				return true
			}
			s.stats.lateRun++
			s.execute(m, l.recipe, l.runs, l.sent)
			m.job.lost, m.job.late = true, true
			if !slices.ContainsFunc(m.starts, func(a simLost) bool { return a.sent.Equal(l.sent) }) {
				// A job of the pilot was taken for this one before.
				m.job.givenUp = true
				s.givenUp[l.recipe] += l.runs
			}
		}
		return true
	})
}

func (s *sim) hidden(m *simModule) bool { return m.ship != s.ship || m.hidden.After(s.time) }

func (s *sim) jobJSON(j *simJob) string {
	if j == nil {
		return "null"
	}
	state, left := "running", fmt.Sprintf(`"seconds_left":%f,`, max(0, j.end.Sub(s.time).Seconds()))
	switch {
	case j.paused:
		state, left = "paused", ""
	case !j.end.After(s.time):
		state = "ready"
	}
	if j.recipe == simRefine {
		return fmt.Sprintf(`{"job_id":%s,"recipe":"R%s","recipe_id":%s,"state":%q,"runs":%d.0,%s"started_by_you":%v,"makes":[{"type_id":201,"quantity":%d.0},{"type_id":202,"quantity":%f}]}`, j.id, j.recipe, j.recipe, state, j.runs, left, j.mine, 100*j.runs, 4.1*float64(j.runs))
	}
	return fmt.Sprintf(`{"job_id":%s,"recipe":"R%s","recipe_id":%s,"state":%q,"runs":%d.0,%s"started_by_you":%v,"makes":[{"type_id":%s,"quantity":%d.0}]}`, j.id, j.recipe, j.recipe, state, j.runs, left, j.mine, j.recipe, j.runs)
}

func (s *sim) Call(_ context.Context, command string, args map[string]json.RawMessage) (gp.Reply, error) {
	if err := allow.Check(command, args, allow.Produce); err != nil {
		s.fatalf("the allow list refuses %s: %v", command, err)
	}
	s.checkRate(command)
	class, _ := allow.ClassOf(command)
	if class == allow.Produce {
		id := string(args["module_id"])
		s.checkPace(command, id)
		if s.control.State != StateRunning {
			s.fatalf("%s while %s", command, s.control.State)
		}
		defer func() {
			s.acted = s.time
			if id != "" {
				s.module(id).acted = s.time
			}
		}()
	}
	if raw, ok := args["module_id"]; ok && class == allow.Produce {
		if s.control.bars(string(raw)) {
			s.fatalf("%s in module %s, which is not allowed", command, raw)
		}
		if s.away {
			s.fatalf("%s in module %s, in a ship that is not home", command, raw)
		}
	}
	if class == allow.Produce && s.away {
		s.fatalf("%s in a ship that is not home", command)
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
		if command == "start_job" {
			s.lose(s.module(string(args["module_id"])), string(args["recipe_id"]), atoi(args["runs"]))
		}
		s.pass(s.between(5, 60))
		return gp.Reply{}, gp.ErrTimeout
	}
	if command == "list_cargo" && s.blind > 0 {
		s.blind--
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
		if s.time.Sub(s.readAt) > time.Minute {
			s.gapAt = s.time
		}
		if s.time.Sub(s.readAt) > maxGap-10*time.Second {
			s.recount()
		}
		s.readAt, s.unread = s.time, false
		counts := s.counts()
		var rows []string
		for _, m := range s.modules {
			if s.hidden(m) {
				if m.missed.IsZero() {
					m.missed = s.time
				}
				m.blank, m.shown = 0, true // The next ones are another row.
				if m.job != nil {
					m.job.met = false
				}
				continue
			}
			m.shows = s.time
			back := !m.missed.IsZero() || s.gapAt.Equal(s.time)
			m.missed = time.Time{}
			job := "null"
			if m.job != nil && !s.lacks(m, back) {
				job, m.shown = s.jobJSON(m.job), true
				m.job.read, m.job.readEnd, m.job.readPaused = true, m.job.end, m.job.paused
				m.job.told, m.job.once = true, true
				m.job.met = m.job.met || !s.control.bars(m.id)
			} else {
				s.readFree(m, counts)
			}
			rows = append(rows, fmt.Sprintf(`{"module_id":%s,"name":"Printer","online":%v,"job":%s}`, m.id, !s.chance(0.01), job))
		}
		s.arrive(len(rows) > 0)
		return `{"modules":[` + strings.Join(rows, ",") + `]}`, nil
	case "list_cargo":
		s.wide = s.room[0] >= simNeeds
		items := []string{}
		for _, recipe := range simRecipes {
			n := s.cargo[recipe]
			if recipe == s.lagged.recipe && s.time.Before(s.lagUntil) {
				// The planner cannot know of the output: its work is planned again.
				s.stats.lags++
				n -= s.lagged.runs
				s.lost[recipe] += s.lagged.runs
			}
			items = append(items, fmt.Sprintf(`{"recipe":%q,"quantity":%d}`, recipe, n))
		}
		if s.mode.refine {
			items = append(items, fmt.Sprintf(`{"recipe":%q,"quantity":%d}`, simOre, s.cargo[simOre]))
		}
		return fmt.Sprintf(`{"containers":[{"dedicated":false,"free":%f},{"dedicated":true,"free":9.0},{"dedicated":false,"free":%f}],"items":[%s]}`, s.room[0], s.room[1], strings.Join(items, ",")), nil
	case "list_recipes":
		if s.chance(0.01) { // The pilot steps in while the engine looks around.
			s.control.State = StatePaused
		}
		if s.chance(0.01) {
			s.control.Excluded = map[string]bool{string(args["module_id"]): true}
		}
		if string(args["recipe_id"]) == simRefine {
			ore := s.cargo[simOre]
			if s.time.Before(s.oreLate) {
				s.stats.lagging++
				ore += s.oreTaken
			}
			s.looked = true
			return fmt.Sprintf(`{"recipes":[{"recipe_id":20,"name":"R20","kind":"refine","max_runs":%d,"runs_covered":%d,"run_seconds":6.0,
				"inputs_per_run":[{"name":"Ore","type_id":200,"per_run":%d.0,"you_have":%d.0,"stacks":[]}],
				"outputs_per_run":[{"name":"Rock","type_id":201,"per_run":100.0},{"name":"Salt","type_id":202,"per_run":10.0}]}]}`, simBatch, ore/simPerRun, simPerRun, ore), nil
		}
		covered := 100
		if s.chance(0.1) {
			covered = 0
		}
		outputs := fmt.Sprintf(`[{"name":"R","type_id":%s,"per_run":1.0}]`, args["recipe_id"])
		if s.chance(0.2) {
			s.stats.unknownOutputs++
			outputs = "[]"
		}
		return fmt.Sprintf(`{"recipes":[{"recipe_id":%s,"name":"R%s","max_runs":5,"runs_covered":%d,"run_seconds":%d.0,"inputs_per_run":[],"outputs_per_run":%s}]}`, args["recipe_id"], args["recipe_id"], covered, simSeconds[string(args["recipe_id"])], outputs), nil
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
	if s.control.Goal == "" {
		s.fatalf("a start without a goal")
	}
	if m.job == nil && s.chance(0.01) { // The pilot was faster.
		s.sameByHand(m)
	}
	if m.job != nil {
		s.stats.busy++
		m.job.told, m.job.once = true, true
		if s.chance(0.2) {
			s.flicker(m)
		}
		return gameError("busy", `,"job":`+s.jobJSON(m.job)), nil
	}
	refuse := func(reason, detail string) (string, error) {
		s.stats.refusals++
		return gameError(reason, detail), nil
	}
	switch {
	case runs < 1 || runs > s.most(recipe):
		s.fatalf("%d runs asked for", runs)
	case recipe == simRefine && withItems:
		s.fatalf("a refine that names stacks")
	case s.chance(0.12):
		if !s.use(m, recipe, runs) {
			return refuse("missing_input", "")
		}
		if recipe == simRefine {
			s.stats.refineLost++
		}
		s.execute(m, recipe, runs, s.time)
		m.job.lost = true
		s.lose(m, recipe, runs)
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
		s.lose(m, recipe, runs)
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
	if !s.use(m, recipe, runs) {
		return refuse("missing_input", "")
	}
	return fmt.Sprintf(`{"job_id":%s,"runs":%d.0}`, s.execute(m, recipe, runs, s.time), runs), nil
}

func (s *sim) collect(id string) (string, error) {
	m := s.module(id)
	if m.job == nil {
		return gameError("nothing_made", ""), nil
	}
	if m.job.pilot {
		s.checkClaim(m)
	}
	if m.job.end.After(s.time) {
		s.fatalf("collected a running job")
	}
	switch {
	case s.chance(0.1):
		s.stats.lostCollects++
		return "", gp.ErrTimeout
	case s.full():
		// Once for each time there was more room or the pilot asked, however long it lasts.
		// And after TRoomRetry in any case.
		now := simTry{s.changes, s.presses, s.time}
		if last, tried := s.tried[m.job.id]; tried && last.changes == now.changes && last.presses == now.presses {
			if s.stats.lateTries++; s.time.Sub(last.at) < TRoomRetry {
				s.fatalf("job %s does not fit into the hold, and it was collected again with nothing changed", m.job.id)
			}
		}
		s.stats.noRoom++
		s.tried[m.job.id], s.wide = now, false
		refusal := gameError("refused", fmt.Sprintf(`,"game_reason":"DigitalChemistryJobError_DestinationFull","game_values":{"free":%f,"required":%d.0}`, s.room[0]+s.room[1], simNeeds))
		if s.chance(0.1) { // The pilot has seen it and empties the hold, and the client hangs.
			s.stats.emptied++
			s.changes++
			s.fullUntil, s.room, s.blind = s.time, [2]float64{400, 400}, s.rnd.Intn(4)
		}
		return refusal, nil
	}
	s.cargo[m.job.recipe] += m.job.runs
	if s.chance(0.15) {
		s.lagged, s.lagUntil = simLate{recipe: m.job.recipe, runs: m.job.runs}, s.time.Add(s.between(5, 60))
	}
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
		if i.Recipe == simOre {
			left[simRefine] = max(0, i.Quantity-s.keep) / simPerRun
			continue
		}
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
		if m.Job != nil && m.Job.RecipeID != simRefine && !greedy && strings.Contains(string(m.entry), `"type_id":`) {
			left[m.Job.RecipeID] -= m.Job.Runs
		}
		if s.engine.allowed.bars(m.ID) && (m.Job == nil || m.Name != "") {
			s.fatalf("the planner is offered the excluded module %s", m.ID)
		}
		if m.Name != "" {
			known = append(known, m.ID)
		}
	}
	s.checkKnown(modules)
	s.planned, s.ran = map[string]int{}, map[string]int{}
	plan := Plan{Incomplete: len(known) == 0 || s.chance(0.1)}
	for _, recipe := range s.recipes() {
		for runs := left[recipe]; runs > 0 && len(known) > 0; {
			n := 1 + s.rnd.Intn(runs)
			step := Step{ModuleID: known[s.rnd.Intn(len(known))], RecipeID: recipe, Runs: n, ItemIDs: []string{"720000000001"}}
			if recipe == simRefine {
				step.ItemIDs, step.Refine, step.Keep = nil, true, s.keep
			}
			plan.Steps = append(plan.Steps, step)
			runs -= n
			s.planned[recipe] += n
		}
	}
	return plan, nil
}

// emit follows the stops as the site does.
func (s *sim) emit(d Decision) {
	s.feed = append(s.feed, d)
	key := d.Reason + d.Recipe
	switch {
	case !slices.Contains(decisionKinds, d.Kind) || d.Resume != s.control.Resume:
		s.fatalf("%+v", d)
	case d.Kind == WaitingPilot:
		s.stats.stops++
		s.stops[key] = true
	case d.Kind == WaitingOver && !s.stops[key]:
		s.fatalf("%+v ends nothing", d)
	case d.Kind == WaitingOver:
		s.stats.stopsOver++
		delete(s.stops, key)
	}
}

// checkStops fails if the site believes in a stop that the engine does not know.
func (s *sim) checkStops() {
	n := len(s.engine.waits)
	if s.engine.told {
		n++
	}
	if n != len(s.stops) {
		s.fatalf("the site knows the stops %v, the engine %v and away: %v", s.stops, s.engine.waits, s.engine.told)
	}
}

// boot starts the program, with what the last run of it has saved.
func (s *sim) boot() {
	s.gapAt, s.held, s.unread = s.time, nil, true
	s.setBack()
	s.recount()
	for _, m := range s.modules {
		for i := range m.starts {
			m.starts[i].byHandLater = false
		}
	}
	s.engine = &Engine{GP: s, Planner: s, Clock: s,
		Emit:    s.emit,
		Control: func() Control { return s.control },
		Config: Config{HoldFor: s.mode.holdFor, MaxChecksPerTick: s.maxChecks(), ActionsPerTick: s.perTick(), Persist: func(state State) (err error) {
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
			s.checkClaims()
			s.pass(s.between(20, 4000))
			s.boot()
		}
	}()
	s.stats.ticks++
	s.moved = false
	if s.engine.round == nil {
		s.newRound()
	}
	open, acted := s.engine.round, len(s.inRound)
	told, starts := len(s.feed), s.stats.starts
	s.setBack()
	s.forget()
	s.standAside()
	s.toldGoal = cmp.Or(s.control.Goal, s.toldGoal)
	if !s.engine.away {
		s.leftKey = s.approval()
	}
	reached, _ = s.engine.Tick(context.Background())
	if n := len(s.inRound); n == 2 && acted == 1 {
		s.stats.rounds++
	} else {
		s.stats.longest = max(s.stats.longest, n)
	}
	if open != nil && s.engine.round == nil && len(s.inRound) == acted {
		s.stats.cut++
		if s.control.State != StateRunning || !maps.Equal(open.control.Excluded, s.control.Excluded) || open.control.Goal != s.control.Goal {
			s.stats.stopped++
		}
	}
	if s.engine.away && s.moved { // A word of the pilot was lost with the program: it waits for another.
		s.away, s.home, s.awayKey = true, s.oldHome, s.approval()
	}
	if s.stats.starts > starts && slices.ContainsFunc(s.feed[told:], func(d Decision) bool { return strings.Contains(d.Text, "did not come back") }) {
		s.fatalf("a start in the tick that gave something up")
	}
	s.checkClaims()
	for _, m := range s.modules {
		m.follow()
	}
	s.checkHeld()
	s.checkStops()
	s.checkOwn()
	s.checkHidden("")
	s.checkLeft()
	s.checkRoom()
	state := s.engine.Snapshot()
	for _, recipe := range s.recipes() {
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
	if s.chance(0.002) {
		s.control.Only = nil
		for _, m := range s.modules {
			if s.rnd.Intn(2) == 0 {
				s.control.Only = append(s.control.Only, m.id)
			}
		}
	}
	if s.chance(0.02) {
		s.control.Excluded, s.control.Only = nil, nil
	}
	if s.chance(0.001) {
		s.control.Goal = ""
	}
	if s.chance(0.03) {
		s.control.Goal = s.goalID
	}
	if s.control.Goal != "" && s.chance(0.0005) {
		s.setGoal(s.goalID + "+")
	}
	if s.mode.ships && (s.chance(0.001) || s.home >= 0 && s.ship != s.home && s.chance(0.01)) {
		s.stats.swaps++
		s.ship = 1 - s.ship
		s.cargo, s.lagUntil = s.cargos[s.ship], time.Time{}
	}
	if s.chance(0.006) {
		s.control.State = []string{StatePaused, StateIdle}[s.rnd.Intn(2)]
	}
	if s.chance(0.05) {
		s.control.State = StateRunning
	}
	if s.chance(0.002) {
		s.resume()
	}
	s.oreByHand()
	s.moveCargo()
	if s.mode.ships && s.ship == s.home && s.chance(0.01) {
		s.resume()
	}
	if s.chance(0.0005) { // The site has lost some presses.
		s.control.Resume = uint64(s.rnd.Intn(int(s.control.Resume) + 1))
	}
	if s.chance(0.002) {
		s.stats.outages++
		s.outage = s.time.Add(s.between(60, 600))
	}
	for _, l := range s.late { // The call is on its way: nobody sees its job until it is too old.
		if s.chance(0.05) {
			s.stats.barredLate++
			s.control.Excluded = map[string]bool{l.module: true}
			s.outage = s.time.Add(s.between(60, 300))
		}
	}
	lost := slices.ContainsFunc(s.modules, func(m *simModule) bool {
		return m.job == nil && slices.ContainsFunc(m.starts, func(l simLost) bool { return s.time.Sub(l.sent) < time.Minute })
	})
	if s.chance(0.0005) || lost && s.chance(0.02) { // Nobody is there for days, or almost.
		s.stats.naps++
		s.control.State = StateIdle
		s.tick()
		s.pass(s.between(3600, 4*24*3600))
		for _, m := range s.modules {
			if m.ship == s.ship && m.job == nil && s.rnd.Intn(2) == 0 {
				s.sameByHand(m)
			}
			m.awayAt = s.time
		}
		s.control.State = StateRunning
	}
	if s.chance(0.001) { // The computer sleeps.
		s.stats.jumps++
		most := 9 * 3600
		if s.rnd.Intn(4) == 0 {
			most *= 8
		}
		s.pass(s.between(660, most))
		s.gapAt = s.time
	}
	if s.chance(0.001) { // The clock is set back.
		s.stats.jumps++
		s.recount()
		s.offset -= s.between(1, 3600)
	}
	if s.mode.restarts && s.chance(0.005) {
		s.stats.restarts++
		s.pass(s.between(20, 4000))
		s.boot()
	}
	away := 0
	for _, m := range s.modules {
		if m.ship == s.ship && s.hidden(m) {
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
		if j := m.job; !s.hidden(m) && j != nil && j.told && s.engine.own[m.id] != j.id && s.chance(0.01) {
			s.flicker(m)
		}
		if s.control.State != StateRunning || s.control.bars(m.id) {
			m.awayAt = s.time
		}
		if j := m.job; j != nil && j.paused && (!s.faulty || s.chance(0.005)) {
			j.paused, j.end = false, s.time.Add(j.left)
		} else if j != nil && !j.paused && j.end.After(s.time) && s.chance(0.001) {
			s.stats.pauses++
			j.paused, j.left, j.end = true, j.end.Sub(s.time), s.time.Add(100*365*24*time.Hour)
		}
		if m.ship != s.ship {
			continue
		}
		waiting := slices.ContainsFunc(m.starts, func(l simLost) bool { return s.time.Sub(l.sent) < time.Hour })
		switch {
		case m.job == nil && (s.chance(0.001) || waiting && s.chance(0.01)):
			s.sameByHand(m)
		case m.job == nil && s.chance(0.001):
			s.byHand(m, "99", 1+s.rnd.Intn(5), true)
		case m.job == nil && s.chance(0.001):
			s.byHand(m, simRecipes[0], 1+s.rnd.Intn(5), false)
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
		// A day after a start without an answer, its job may be the pilot's.
		old := m.job.lost && s.time.Sub(m.job.sent) > restoredFor
		if m.awayAt.Before(m.job.sent) && !m.job.excused && !old {
			s.fatalf("job %+v in module %s was given up", *m.job, m.id)
		}
		m.job.givenUp = true
		s.givenUp[m.job.recipe] += m.job.runs
	}
}

// checkHidden fails if the engine forgets its job, or a lost start that has
// become one, in a module that is not there before the window is over.
// Afterwards the work may be done again. It makes no difference if the engine has taken
// the job for the pilot's. Only for a job it was never told of there is no window: its
// lost start was taken for the start of another job. Then a start of its recipe while
// the module is not there may do the work again.
func (s *sim) checkHidden(started string) {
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
		end := m.job.readEnd
		if m.job.readPaused {
			end = m.missed.Add(-Tick)
		}
		early := s.time.Sub(m.missed) < window || m.job.known(s.time) || ok && s.time.Sub(end) < window-dueDrift
		if early && (m.job.told || !m.job.givenUp) {
			s.fatalf("job %+v in module %s, missing since %v, was given up too early: %+v", *m.job, m.id, m.missed, known)
		}
		if end.Sub(m.missed) > DefaultOutOfSightFor {
			s.stats.longForfeited++
		}
		if !ok && s.engine.own[m.id] == m.job.id {
			s.fatalf("job %+v in the hidden module %s is not kept", *m.job, m.id)
		}
		if m.job.givenUp && !ok && !m.job.once && m.job.recipe != started {
			continue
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
		// or no reading since then has shown the job while it was allowed there, or it has
		// recognized the job and will collect it.
		if !m.missed.IsZero() || !m.job.met || s.engine.own[m.id] == m.job.id {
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

// setGoal changes the goal, maybe while work of the last one is running.
func (s *sim) setGoal(id string) {
	s.stats.goals++
	s.goalID, s.goalAt, s.control.Goal = id, s.time, id
	s.need, s.spent, s.givenUp, s.lost = map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	for _, recipe := range simRecipes {
		have := s.cargo[recipe]
		if s.mode.ships { // The work may go on in either.
			have = min(s.cargos[0][recipe], s.cargos[1][recipe])
		}
		s.need[recipe] = max(0, s.want[recipe]-have)
	}
	for _, m := range s.modules {
		// The planner stops counting on a job of the pilot whose module goes away.
		if m.job != nil && !m.job.excused && !m.job.pilot && !s.mode.ships {
			s.need[m.job.recipe] = max(0, s.need[m.job.recipe]-m.job.runs)
		}
	}
}

// wait is until the next tick, as produce.Local has it.
func (s *sim) wait() time.Duration {
	if !s.engine.Eager() {
		return Tick
	}
	return min(max(0, s.engine.NotBefore().Sub(s.Now())), Tick)
}

func (s *sim) goal(n int) {
	for _, recipe := range simRecipes {
		s.want[recipe] += simRuns
	}
	if s.mode.refine {
		s.keep = s.rnd.Intn(4) * 12
		for _, cargo := range s.cargos {
			cargo[simOre] += simDug + s.rnd.Intn(30)
			if s.mode.busy {
				cargo[simOre] += 4 * simDug
			}
		}
	}
	s.setGoal(fmt.Sprint("goal ", n))
	s.faulty = true
	for i := range simFaulty + simHealed {
		if i == simFaulty {
			s.faulty, s.outage = false, time.Time{}
			s.control = Control{State: StateRunning, Goal: s.goalID, Resume: s.control.Resume}
			s.resume()
		}
		s.pass(s.wait())
		s.disturb()
		if !s.faulty {
			s.rescue()
			// Work that is lost with a module may need more than the budget.
			if i%500 == 0 {
				s.resume()
			}
		}
		if s.tick() {
			s.stats.done++
			for _, recipe := range simRecipes {
				if s.cargo[recipe] < s.want[recipe] {
					s.fatalf("done with %d of %d of %s", s.cargo[recipe], s.want[recipe], recipe)
				}
			}
			if left := s.cargo[simOre]; s.mode.refine && left-s.keep >= simPerRun && s.time.Sub(s.oreAt) > simOreWait {
				s.fatalf("done with %d units of ore, %d are to stay", left, s.keep)
			}
			return
		}
	}
	s.fatalf("goal %d is not reached: cargo %v of %v", n, s.cargo, s.want)
}

// simFound holds the seeds that have found a defect, by mode. They are tried on top
// of the others. What a seed does changes with the engine and the simulation.
var simFound = map[string][]int64{
	// The late job of a lost start, in an excluded module, did not touch the plan.
	// The other two of server, and that with restarts: the plan was made from a reading
	// without the module of a job that was not known as ours, and its work was done again.
	// A job that was not known as ours was forgotten when a reading lacked it, or its
	// module. That of the pilot (local 10, with restarts 13, and most others) shows in the
	// plan. Where it was the engine's own, its work was started again before the window was
	// over: local 31, 59, with restarts 49, server 12, 23, with restarts 13, 14, two ships 19.
	"server": {547, 2, 137, 12, 23},
	// The last one: the first goal came while the pilot was in the other ship.
	"server with two ships": {50102, 19, 448782525091},
	// The last one, and those of refining: the harness took a job for left without a word
	// although no reading had shown it since its module was back, or allowed.
	"server with restarts": {32, 13, 14, 130911068813},
	// The second: a round went on after the game did not know a module it had listed. The third:
	// the harness missed a press for an engine that was waiting in its own ship. The last: the
	// game told late what a start had taken, the pilot took ore out, and too little stayed.
	"refining in two ships":     {1028834675653, 726447732640, 1038608561728, 822948869386},
	"refining without restarts": {64251806416},
	// Idle after a lost start, a reading without a job, and then the pilot's job was
	// taken: at once, after a restart, or in a module that had been out of sight (405). In
	// 43 readings had shown that the start came to nothing.
	"local": {10, 31, 59},
	// A busy reply named a job, and the harness took the reading without it for a free one.
	"two ships":           {664},
	"local with restarts": {13, 39, 43, 49, 405},
	// The harness gave a job the blank readings left over from the one before: with its own
	// that made three in a row. The engine without the start after refused stacks as well.
	"greedy planner": {65, 737241703156, 175741069120, 202435899287, 198027250404},
}

func TestSimulation(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	seeds := simSeeds
	if os.Getenv("ENGINE_SIM_FULL") != "" {
		seeds = simFull
	}
	random, _ := strconv.Atoi(os.Getenv("ENGINE_SIM_RANDOM"))
	for _, mode := range []simMode{
		{name: "local"},
		{name: "local with restarts", restarts: true},
		{name: "greedy planner", restarts: true, greedy: true},
		{name: "two ships", restarts: true, ships: true},
		{name: "server with two ships", late: 90 * time.Second, holdFor: DefaultUnconfirmedFor, ships: true},
		{name: "server", late: 90 * time.Second, holdFor: DefaultUnconfirmedFor},
		{name: "server with restarts", late: 90 * time.Second, holdFor: DefaultUnconfirmedFor, restarts: true},
		{name: "refining", restarts: true, refine: true},
		// Without restarts the state cannot be saved now and then: a start is put off after its check.
		{name: "refining without restarts", refine: true},
		{name: "refining on the server", late: 90 * time.Second, holdFor: DefaultUnconfirmedFor, restarts: true, refine: true},
		{name: "refining in two ships", restarts: true, ships: true, refine: true},
		{name: "ten modules", restarts: true, refine: true, busy: true},
		{name: "ten modules on the server", late: 90 * time.Second, holdFor: DefaultUnconfirmedFor, refine: true, busy: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			stats := &simStats{}
			tried := slices.Clone(simFound[mode.name])
			for seed := range int64(seeds) {
				tried = append(tried, seed)
			}
			for range random {
				tried = append(tried, rand.Int63n(1<<40))
			}
			for _, seed := range tried {
				s := &sim{t: t, seed: seed, mode: mode, rnd: rand.New(rand.NewSource(seed)), stats: stats,
					time: time.Unix(1_700_000_000, 0), control: Control{State: StateRunning, Goal: "goal"},
					modules: []*simModule{{id: "1"}, {id: "2"}, {id: "3"}, {id: "4"}},
					cargos:  [2]map[string]int{{}, {}}, want: map[string]int{}, planned: map[string]int{}, ran: map[string]int{}, stops: map[string]bool{},
					room: [2]float64{400, 400}, tried: map[string]simTry{}}
				s.cargo, s.home = s.cargos[0], -1
				if mode.ships {
					s.modules = append(s.modules, &simModule{id: "11", ship: 1}, &simModule{id: "12", ship: 1}, &simModule{id: "13", ship: 1})
				}
				if mode.busy {
					for id := 5; id <= 10; id++ {
						s.modules = append(s.modules, &simModule{id: fmt.Sprint(id)})
					}
				}
				s.boot()
				for n := range simGoals {
					s.goal(n)
				}
			}
			if stats.rounds == 0 || stats.stopped == 0 || stats.longest < 4 {
				t.Errorf("hardly a tick had more than one action: %+v", *stats)
			}
			t.Logf("%d goals: %+v", len(tried)*simGoals, *stats)
		})
	}
}
