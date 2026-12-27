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
