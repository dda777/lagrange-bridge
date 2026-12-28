package observe

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

var at = time.UnixMilli(1_700_000_000_000)

func module(job *Job) []Module {
	return []Module{{ID: "1", Name: "Printer", Online: true, Job: job}}
}

func job(id, state string) *Job {
	return &Job{ID: id, RecipeID: "7", Recipe: "Lens", State: state, Runs: 5}
}

func kinds(events []Event) []string {
	var got []string
	for _, e := range events {
		got = append(got, e.Kind)
	}
	return got
}

func check(t *testing.T, prev, cur []Module, want ...string) []Event {
	t.Helper()
	events := Diff(prev, cur, at)
	if got := kinds(events); !reflect.DeepEqual(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
	return events
}

func TestNewJobIsStarted(t *testing.T) {
	events := check(t, module(nil), module(job("10", "running")), JobStarted)
	want := Event{At: at, Kind: JobStarted, Data: map[string]any{"module": "Printer", "recipe": "Lens", "recipeId": "7", "runs": 5}}
	if len(events) == 1 && !reflect.DeepEqual(events[0], want) {
		t.Errorf("%+v", events[0])
	}
}

func TestGoneJobIsCollected(t *testing.T) {
	check(t, module(job("10", "ready")), module(nil), JobCollected)
}

func TestReplacedJobIsCollectedThenStarted(t *testing.T) {
	next := job("11", "running")
	next.Recipe = "Frame"
	events := check(t, module(job("10", "ready")), module(next), JobCollected, JobStarted)
	if len(events) == 2 && (events[0].Data["recipe"] != "Lens" || events[1].Data["recipe"] != "Frame") {
		t.Errorf("%+v", events)
	}
}

func TestRunningToReady(t *testing.T) {
	check(t, module(job("10", "running")), module(job("10", "ready")), JobReady)
}

func TestToPaused(t *testing.T) {
	check(t, module(job("10", "running")), module(job("10", "paused")), JobPaused)
	check(t, module(job("10", "paused")), module(job("10", "paused")))
}

func TestPausedToRunning(t *testing.T) {
	check(t, module(job("10", "paused")), module(job("10", "running")), JobResumed)
}

func TestModuleGoingOffline(t *testing.T) {
	off := module(nil)
	off[0].Online = false
	events := check(t, module(nil), off, ModuleOffline)
	if len(events) == 1 && !reflect.DeepEqual(events[0].Data, map[string]any{"module": "Printer"}) {
		t.Errorf("%+v", events[0].Data)
	}
	check(t, off, off)
}

func TestFirstSnapshotHasNoEvents(t *testing.T) {
	check(t, nil, module(job("10", "running")))
}

func TestModulesSeenOnOneSideOnlyAreSkipped(t *testing.T) {
	other := []Module{{ID: "2", Name: "Other", Online: true, Job: job("20", "running")}}
	check(t, module(job("10", "running")), other)
}

func TestIDsAreComparedAsStrings(t *testing.T) {
	// The two ids are equal as float64.
	raw := func(jobID string) []Module {
		modules, err := ParseIndustry(json.RawMessage(`{"modules":[{"module_id":"9223372036854775001","name":"N","online":true,"job":{"job_id":` + jobID + `,"recipe":"R","recipe_id":1,"state":"running","runs":1.0}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		return modules
	}
	check(t, raw(`9223372036854775806`), raw(`9223372036854775807`), JobCollected, JobStarted)
	check(t, raw(`9223372036854775807`), raw(`"9223372036854775807"`))
}

func TestParseIndustryFixture(t *testing.T) {
	raw, err := os.ReadFile("../gp/testdata/list_industry.json")
	if err != nil {
		t.Fatal(err)
	}
	modules, err := ParseIndustry(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(modules) != 11 {
		t.Fatalf("%d modules", len(modules))
	}
	got := modules[9]
	want := Module{ID: "700000000010", Name: "Printer", Online: true, Job: &Job{ID: "710000000001", RecipeID: "139", Recipe: "Radiantium Mining Lens", State: "running", Runs: 5, RunsDone: 4}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v %+v", got, got.Job)
	}
	if modules[10].ID != "9223372036854775001" || modules[0].Job != nil {
		t.Errorf("%+v", modules[10])
	}
}

func TestParseIndustryRefusesOtherShapes(t *testing.T) {
	for _, raw := range []string{``, `[]`, `{}`, `{"modules":null}`, `{"modules":[{"name":"no id"}]}`} {
		if _, err := ParseIndustry(json.RawMessage(raw)); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
	if modules, err := ParseIndustry(json.RawMessage(`{"modules":[]}`)); err != nil || modules == nil || len(modules) != 0 {
		t.Errorf("%v %v", modules, err)
	}
}
