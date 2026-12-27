package engine

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestParsePlanFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ParsePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Steps) != 2 || len(plan.Missing) != 0 || plan.Skipped != 0 || plan.Incomplete || plan.Summary == "" {
		t.Fatalf("%+v", plan)
	}
	s := plan.Steps[0]
	want := []string{"720000000100", "720000000101", "720000000102", "720000000103"}
	if s.ModuleID != "700000000001" || s.RecipeID != "129" || s.Runs != 1 || s.Name != "Capacitor" || !reflect.DeepEqual(s.ItemIDs, want) {
		t.Errorf("%+v", s)
	}
	if got := string(s.itemsArg()); got != "[720000000100,720000000101,720000000102,720000000103]" {
		t.Error(got)
	}
}

// The reply of the site's plan routes, shared with the tests of the site.
func TestParsePlanGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/engine-plan.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ParsePlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Steps) != 4 || plan.Goal != "1700000000000" || plan.Summary == "" || plan.Incomplete || plan.Skipped != 0 || plan.Missing != nil || plan.Blocked != nil {
		t.Fatalf("%+v", plan)
	}
	var got []Step
	for _, s := range plan.Steps {
		got = append(got, Step{ModuleID: s.ModuleID, RecipeID: s.RecipeID, Runs: s.Runs, Name: s.Name, ItemIDs: s.ItemIDs})
	}
	plate := []string{"720000000047", "720000000012"}
	capacitor := []string{"720000000012", "720000000025"}
	want := []Step{
		{ModuleID: "700000000002", RecipeID: "66", Runs: 14, Name: "Conductor Winding", ItemIDs: plate[:1]},
		{ModuleID: "700000000003", RecipeID: "69", Runs: 15, Name: "Structural Plate", ItemIDs: plate},
		{ModuleID: "700000000002", RecipeID: "129", Runs: 1, Name: "Capacitor", ItemIDs: capacitor},
		{ModuleID: "700000000003", RecipeID: "129", Runs: 1, Name: "Capacitor", ItemIDs: capacitor},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	// What the site sends when nothing is left to make.
	done, err := ParsePlan(json.RawMessage(`{"summary":"Nothing left to make","remaining":[],"printOrder":[],"plannerLink":"x","notes":[],"data":{},"goal":"17"}`))
	if err != nil || done.Incomplete || len(done.Steps) != 0 || done.Goal != "17" {
		t.Errorf("%+v %v", done, err)
	}
}

func TestParsePlanRows(t *testing.T) {
	plan, err := ParsePlan(json.RawMessage(`{"printOrder":[
		{"module":"Mk #2 Printer #11","item":"A","recipeId":1,"runs":5,"totalRuns":12},
		{"module":"P #12","item":"B","recipeId":2,"runs":1,"needsInstall":true},
		{"module":"P","item":"C","recipeId":3,"runs":1},
		{"module":"P #13","item":"D","recipeId":4,"runs":0},
		{"module":"P #9223372036854775001","item":"E","recipeId":"5","runs":2,"itemIds":["9223372036854775002",6]}],
		"missing":{"materials":[{"need":"Water"}],"ores":[{"item":"Hoarfrost"}],"noSource":[{"need":"X"}]},"summary":"S",
		"blocked":[{"items":["F","G"],"needsProducer":"Assembler"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Steps) != 2 || plan.Skipped != 3 || !plan.Incomplete || !reflect.DeepEqual(plan.Blocked, []string{"F (no Assembler)", "G (no Assembler)"}) || plan.Summary != "S" || !reflect.DeepEqual(plan.Missing, []string{"Water", "Hoarfrost", "X"}) {
		t.Fatalf("%+v", plan)
	}
	if s := plan.Steps[0]; s.ModuleID != "11" || s.Runs != 12 {
		t.Errorf("%+v", s)
	}
	if s := plan.Steps[1]; s.ModuleID != "9223372036854775001" || string(s.recipeArg()) != `"5"` || string(s.itemsArg()) != `["9223372036854775002",6]` {
		t.Errorf("%+v", s)
	}
}

func TestIncompletePlans(t *testing.T) {
	for _, raw := range []string{
		`{"printOrder":[],"blocked":[{"items":["F"],"needsProducer":"A"}]}`,
		`{"printOrder":[],"blocked":[7]}`,
		`{"printOrder":[],"missing":{"noSource":[{"need":"X"}]}}`,
		`{"printOrder":[],"missing":{"materials":[{}]}}`,
		`{"printOrder":[],"missing":{"ores":[{"item":"X"}]}}`,
		`{"printOrder":[],"remaining":[{"item":"X"}]}`,
		`{"printOrder":[{"module":"P #1","recipeId":1,"runs":0}]}`,
	} {
		if plan, err := ParsePlan(json.RawMessage(raw)); err != nil || !plan.Incomplete {
			t.Errorf("%s: %+v %v", raw, plan, err)
		}
	}
	for _, raw := range []string{
		`{"printOrder":[],"remaining":[]}`,
		`{"printOrder":[{"module":"P #1","recipeId":1,"runs":1}],"remaining":[{"item":"X"}],"blocked":[],"missing":{"noSource":[]}}`,
	} {
		if plan, err := ParsePlan(json.RawMessage(raw)); err != nil || plan.Incomplete {
			t.Errorf("%s: %+v %v", raw, plan, err)
		}
	}
}

func TestParsePlanRefusesOtherShapes(t *testing.T) {
	for _, raw := range []string{``, `[]`, `{}`, `{"error":"x"}`, `{"printOrder":null}`, `{"printOrder":[{"module":"P #1","recipeId":1,"runs":1,"itemIds":[true]}]}`} {
		if _, err := ParsePlan(json.RawMessage(raw)); err == nil {
			t.Errorf("%q accepted", raw)
		}
	}
}

func TestRawID(t *testing.T) {
	for _, c := range []struct{ id, raw, want string }{
		{"12", `"12"`, `"12"`},
		{"12", `12`, `12`},
		{"12", `13`, `12`},
		{"12", ``, `12`},
		{"9223372036854775001", ``, `"9223372036854775001"`},
		{"9223372036854775001", `9223372036854775001`, `9223372036854775001`},
	} {
		if got := string(rawID(c.id, json.RawMessage(c.raw))); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
