package bridge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestNormalizeIndustry(t *testing.T) {
	long := strings.Repeat("я", 80)
	for name, c := range map[string]struct{ in, want string }{
		"free module": {
			`{"modules":[{"module_id":7,"name":"Printer","kind":"printer","online":true,"job":null,"power":3}],"note":"x"}`,
			`{"modules":[{"job":null,"kind":"printer","module_id":7,"name":"Printer","online":true}]}`},
		"job": {
			`{"modules":[{"module_id":7,"online":true,"job":{"job_id":9,"recipe":"Lens","recipe_id":1,"state":"running","runs":5.0,"runs_done":0,"runs_produced":null,"seconds_left":12.5,"started_by_you":true,"paused_by":null,"consumed":[{"type_id":1}],"makes":[{"type_id":2,"type_name":"Lens","quantity":5.0,"unit":"units"}]}}]}`,
			`{"modules":[{"job":{"job_id":9,"makes":[{"quantity":5.0,"type_id":2,"type_name":"Lens"}],"recipe":"Lens","recipe_id":1,"runs":5.0,"runs_done":0,"seconds_left":12.5,"started_by_you":true,"state":"running"},"module_id":7,"online":true}]}`},
		"no job key": {`{"modules":[{"module_id":7}]}`, `{"modules":[{"job":null,"module_id":7}]}`},
		// The site reads JSON numbers as doubles and refuses the ones it cannot hold.
		"large ids": {
			`{"modules":[{"module_id":9223372036854775001,"job":{"job_id":"9223372036854775002","recipe_id":9007199254740991}}]}`,
			`{"modules":[{"job":{"job_id":"9223372036854775002","recipe_id":9007199254740991},"module_id":"9223372036854775001"}]}`},
		// A field of the wrong kind would have the whole snapshot refused.
		"wrong kinds": {
			`{"modules":[{"module_id":7,"name":5,"kind":{},"online":"yes","job":{"runs":"5","recipe_id":-1,"makes":{},"state":true,"seconds_left":1e999}},{"module_id":-7},{"name":"no id"},8]}`,
			`{"modules":[{"job":{},"module_id":7}]}`},
		"long text": {`{"modules":[{"module_id":7,"name":"` + long + `"}]}`, `{"modules":[{"job":null,"module_id":7,"name":"` + long[:128] + `"}]}`},
		"empty":     {`{"modules":[]}`, `{"modules":[]}`},
	} {
		if got, err := normalizeIndustry([]byte(c.in)); err != nil || string(got) != c.want {
			t.Errorf("%s: %v\n got %s\nwant %s", name, err, got, c.want)
		}
	}
	for _, raw := range []string{``, `[]`, `{}`, `{"modules":null}`, `{"modules":{}}`} {
		if got, err := normalizeIndustry([]byte(raw)); err == nil {
			t.Errorf("%q gave %s", raw, got)
		}
	}
}

func TestNormalizedIndustryFitsTheSite(t *testing.T) {
	count := func(raw []byte) (modules, makes int) {
		var reply struct {
			Modules []struct{ Job *struct{ Makes []any } }
		}
		if err := json.Unmarshal(raw, &reply); err != nil {
			t.Fatal(err)
		}
		if len(reply.Modules) > 0 && reply.Modules[0].Job != nil {
			makes = len(reply.Modules[0].Job.Makes)
		}
		return len(reply.Modules), makes
	}
	build := func(modules, makes int) []byte {
		row := `{"type_id":123456,"type_name":"Structural Plate","quantity":10}`
		module := `{"module_id":70000000%d,"name":"Emergency Printer","kind":"printer","online":true,"job":{"job_id":12345678901,"recipe":"Structural Plate","recipe_id":69,"state":"running","runs":15,"runs_done":3,"seconds_left":61.5,"started_by_you":true,"makes":[` +
			strings.TrimSuffix(strings.Repeat(row+",", makes), ",") + `]}}`
		all := make([]string, modules)
		for i := range all {
			all[i] = fmt.Sprintf(module, i)
		}
		return []byte(`{"modules":[` + strings.Join(all, ",") + `]}`)
	}
	for _, c := range []struct{ modules, makes, wantModules, wantMakes int }{{200, 1, 200, 1}, {230, 0, 200, 0}, {3, 70, 3, 64}} {
		out, err := normalizeIndustry(build(c.modules, c.makes))
		if modules, makes := count(out); err != nil || modules != c.wantModules || makes != c.wantMakes || len(out) > maxIndustry {
			t.Errorf("%+v: %d modules, %d rows, %d bytes, %v", c, modules, makes, len(out), err)
		}
	}
	out, err := normalizeIndustry(build(200, 64))
	if modules, _ := count(out); err != nil || len(out) > maxIndustry || modules == 0 {
		t.Errorf("%d modules, %d bytes, %v", modules, len(out), err)
	}
}

func TestSnapshotCarriesTheNormalizedIndustry(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", `{"modules":[{"module_id":1,"name":"P","online":true,"job":{"job_id":2,"recipe":"Lens","recipe_id":1,"state":"running","runs":5,"runs_produced":null,"consumed":[{"type_id":3}]}}]}`)
	h.tick()
	if got := string(h.site.last(t).Industry); strings.Contains(got, "consumed") || strings.Contains(got, "null") || !strings.Contains(got, `"recipe":"Lens"`) {
		t.Error(got)
	}
}
