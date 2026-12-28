package allow

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

var wantRead = []string{
	"list_industry", "list_cargo", "list_recipes", "list_modules", "list_sections",
	"list_storage", "get_ship_state", "preview_recipe", "available_commands",
}

var wantProduce = []string{"start_job", "collect_output", "pause_job", "resume_job", "stack_all"}

var (
	wantLook = []string{"list_nearby", "list_container", "get_dock_status"}
	wantLoot = []string{"take", "loot"}
)

func catalog(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open("testdata/catalog_names.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	effects := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(s.Text())
		if len(fields) != 3 {
			t.Fatalf("bad catalog line %q", s.Text())
		}
		effects[fields[0]] = fields[2]
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return effects
}

func TestOnlyTheListedCommandsOfTheCatalogAreAllowed(t *testing.T) {
	effects := catalog(t)
	if len(effects) != 300 {
		t.Fatalf("catalog has %d commands, want 300", len(effects))
	}
	want := map[string]Class{}
	for _, n := range wantRead {
		want[n] = Read
	}
	for _, n := range wantProduce {
		want[n] = Produce
	}
	for _, n := range wantLook {
		want[n] = Look
	}
	for _, n := range wantLoot {
		want[n] = Loot
	}
	for name, class := range want {
		effect, ok := effects[name]
		if !ok {
			t.Errorf("%s is not in the game catalog", name)
		}
		if (effect == "read") != (class == Read || class == Look) || Acts(name) == (effect == "read") {
			t.Errorf("%s: catalog effect %q does not fit class %d", name, effect, class)
		}
	}
	for name := range effects {
		err := Check(name, minimal(name), Produce, Look, Loot)
		class, listed := ClassOf(name)
		if wantClass, ok := want[name]; ok {
			if err != nil || !listed || class != wantClass {
				t.Errorf("%s: err=%v class=%d listed=%v", name, err, class, listed)
			}
		} else if !errors.Is(err, ErrNotAllowed) || listed {
			t.Errorf("%s: err=%v listed=%v, want ErrNotAllowed", name, err, listed)
		}
	}
	if got := len(readCommands) + len(produceCommands) + len(lookCommands) + len(lootCommands); got != len(want) {
		t.Errorf("the list has %d commands, want %d", got, len(want))
	}
}

func TestDangerousAndOddNamesAreRefused(t *testing.T) {
	for _, name := range []string{
		"jettison", "jettison_industry_items", "jettison_section", "sign_dapp_transaction",
		"give_money", "warp_to", "stop_job", "", "list_prompts", "answer_prompt", "take_from_container", "approach", "jettison_items",
		"START_JOB", "start_job ", "list_cargo\n", "call-json",
	} {
		if err := Check(name, nil, Produce, Look, Loot); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%q: err=%v, want ErrNotAllowed", name, err)
		}
	}
}

func TestProductionCommandsNeedProduce(t *testing.T) {
	for _, name := range wantProduce {
		if err := Check(name, nil, Look, Loot); !errors.Is(err, ErrProduceOff) {
			t.Errorf("%s: err=%v, want ErrProduceOff", name, err)
		}
	}
	for _, name := range wantRead {
		if err := Check(name, minimal(name)); err != nil {
			t.Errorf("%s: err=%v, want nil", name, err)
		}
	}
}

// Each switch turns on its own group and no other.
func TestGroupsAreSeparate(t *testing.T) {
	all := map[Class][]string{Produce: wantProduce, Look: wantLook, Loot: wantLoot}
	for on := range all {
		for class, names := range all {
			for _, name := range names {
				err := Check(name, minimal(name), on)
				off := ErrLootOff
				if class == Produce {
					off = ErrProduceOff
				}
				if class == on && err != nil || class != on && !errors.Is(err, off) {
					t.Errorf("%s with class %d on: %v", name, on, err)
				}
			}
		}
	}
}

var needs = map[string]string{
	"start_job":      "module_id recipe_id runs",
	"collect_output": "module_id",
	"pause_job":      "module_id",
	"resume_job":     "module_id",
	"list_recipes":   "module_id",
	"preview_recipe": "module_id recipe_id",
	"list_storage":   "ball_id",
	"list_nearby":    "distance category_ids",
	"list_container": "ball_id",
	"take":           "ball_id",
	"loot":           "ball_id",
}

func minimal(command string) map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	for _, key := range strings.Fields(needs[command]) {
		m[key] = json.RawMessage(`1`)
		if key == "category_ids" {
			m[key] = json.RawMessage(`[25]`)
		}
	}
	return m
}

func with(command, key, value string) map[string]json.RawMessage {
	m := minimal(command)
	m[key] = json.RawMessage(value)
	return m
}

func TestArguments(t *testing.T) {
	list := func(n int) string { return "[" + strings.TrimSuffix(strings.Repeat("1,", n), ",") + "]" }
	cases := []struct {
		command, key, value string
		ok                  bool
	}{
		{"start_job", "module_id", `700000000001`, true},
		{"start_job", "module_id", `"9223372036854775001"`, true},
		{"start_job", "module_id", `0`, true},
		{"start_job", "module_id", `-1`, false},
		{"start_job", "module_id", `1.5`, false},
		{"start_job", "module_id", `1e3`, false},
		{"start_job", "module_id", `007`, false},
		{"start_job", "module_id", `123456789012345678901`, false},
		{"start_job", "module_id", `""`, false},
		{"start_job", "module_id", `"12a"`, false},
		{"start_job", "module_id", `"123456789012345678901"`, false},
		{"start_job", "module_id", `null`, false},
		{"start_job", "module_id", `[1]`, false},
		{"start_job", "module_id", `{"id":1}`, false},
		{"start_job", "module_id", `1,"destination_id":2`, false},
		{"start_job", "module_id", ``, false},
		{"start_job", "recipe_id", `12`, true},
		{"start_job", "recipe_id", `true`, false},
		{"list_storage", "ball_id", `"9223372036854775002"`, true},
		{"list_storage", "ball_id", `"x"`, false},
		{"start_job", "runs", `1`, true},
		{"start_job", "runs", `100000`, true},
		{"start_job", "runs", `0`, false},
		{"start_job", "runs", `100001`, false},
		{"start_job", "runs", `"5"`, false},
		{"start_job", "runs", `2.0`, false},
		{"start_job", "item_ids", `[]`, true},
		{"start_job", "item_ids", `[1,"9223372036854775001"]`, true},
		{"start_job", "item_ids", list(512), true},
		{"start_job", "item_ids", list(513), false},
		{"start_job", "item_ids", `1`, false},
		{"start_job", "item_ids", `null`, false},
		{"start_job", "item_ids", `[1,-2]`, false},
		{"start_job", "item_ids", `[[1]]`, false},
		{"list_recipes", "only_runnable", `true`, true},
		{"list_recipes", "only_runnable", `"true"`, false},
		{"available_commands", "only_available", `false`, true},
		{"available_commands", "only_available", `0`, false},
		{"list_cargo", "name", `"Ore"`, true},
		{"list_cargo", "name", `"` + strings.Repeat("я", 100) + `"`, true},
		{"list_cargo", "name", `"` + strings.Repeat("a", 101) + `"`, false},
		{"list_cargo", "name", `7`, false},
		{"list_cargo", "name", `null`, false},
		{"take", "ball_id", `"9223372036828392761"`, true},
		{"take", "ball_id", `-1`, false},
		{"loot", "ball_id", `[1]`, false},
		{"list_nearby", "distance", `10000`, true},
		{"list_nearby", "distance", `100001`, false},
		{"list_nearby", "distance", `0`, false},
		{"list_nearby", "distance", `1.5`, false},
		{"list_nearby", "category_ids", `[2,11,25]`, true},
		{"list_nearby", "category_ids", `[]`, false},
		{"list_nearby", "category_ids", `null`, false},
		{"list_nearby", "category_ids", `[25,6]`, false},
		{"list_nearby", "category_ids", `[25,"6"]`, false},
		{"list_nearby", "category_ids", `6`, false},
	}
	for _, c := range cases {
		err := Check(c.command, with(c.command, c.key, c.value), Produce, Look, Loot)
		if c.ok && err != nil {
			t.Errorf("%s %s=%.40s: %v", c.command, c.key, c.value, err)
		}
		if !c.ok && (!errors.Is(err, ErrBadArgument) || !strings.Contains(err.Error(), c.key)) {
			t.Errorf("%s %s=%.40s: err=%v, want ErrBadArgument naming the key", c.command, c.key, c.value, err)
		}
	}
}

func TestEachCommandTakesOnlyItsOwnKeys(t *testing.T) {
	values := map[string]string{
		"module_id": `1`, "recipe_id": `1`, "ball_id": `1`, "runs": `1`, "item_ids": `[1]`,
		"only_runnable": `true`, "only_available": `true`, "name": `"a"`,
		"destination_id": `1`, "character": `"a"`,
		"distance": `1`, "category_ids": `[25]`, "group_ids": `[1]`, "mine": `true`, "skip_category_ids": `[25]`, "skip_group_ids": `[1]`,
	}
	allowed := map[string]string{
		"list_recipes":       "module_id recipe_id only_runnable",
		"list_cargo":         "name",
		"list_storage":       "ball_id",
		"preview_recipe":     "module_id recipe_id runs item_ids",
		"available_commands": "only_available",
		"start_job":          "module_id recipe_id runs item_ids",
		"collect_output":     "module_id",
		"pause_job":          "module_id",
		"resume_job":         "module_id",
		"list_nearby":        "distance category_ids",
		"list_container":     "ball_id",
		"take":               "ball_id",
		"loot":               "ball_id",
	}
	for _, command := range slices.Concat(wantRead, wantProduce, wantLook, wantLoot) {
		for key, value := range values {
			want := strings.Contains(" "+allowed[command]+" ", " "+key+" ")
			err := Check(command, with(command, key, value), Produce, Look, Loot)
			if want && err != nil {
				t.Errorf("%s %s: %v", command, key, err)
			}
			if !want && !errors.Is(err, ErrBadArgument) {
				t.Errorf("%s %s: err=%v, want ErrBadArgument", command, key, err)
			}
		}
	}
}

func TestRequiredArguments(t *testing.T) {
	for command, keys := range needs {
		if err := Check(command, nil, Produce, Look, Loot); !errors.Is(err, ErrBadArgument) {
			t.Errorf("%s without arguments: err=%v", command, err)
		}
		for _, key := range strings.Fields(keys) {
			m := minimal(command)
			delete(m, key)
			err := Check(command, m, Produce, Look, Loot)
			if !errors.Is(err, ErrBadArgument) || !strings.Contains(err.Error(), `"`+key+`"`) {
				t.Errorf("%s without %s: err=%v, want ErrBadArgument naming the key", command, key, err)
			}
		}
	}
}

func TestStartJobWithoutRunsIsRefused(t *testing.T) {
	m := minimal("start_job")
	delete(m, "runs")
	err := Check("start_job", m, Produce, Look, Loot)
	if !errors.Is(err, ErrBadArgument) || !strings.Contains(err.Error(), "runs") {
		t.Errorf("err=%v", err)
	}
}

func TestValuesMustBeStrictJSON(t *testing.T) {
	for _, value := range []string{"1\u00a0", "\u00a01", "1\v", "1\f", "1\u0085", "1\u2028"} {
		if err := Check("pause_job", with("pause_job", "module_id", value), Produce, Look, Loot); !errors.Is(err, ErrBadArgument) {
			t.Errorf("%q: err=%v", value, err)
		}
	}
	if err := Check("pause_job", with("pause_job", "module_id", " \t\r\n1 \t\r\n"), Produce, Look, Loot); err != nil {
		t.Errorf("JSON whitespace: %v", err)
	}
}

func TestStringsMustBeUnicodeText(t *testing.T) {
	for _, value := range []string{
		"\"a\xff\"", "\"\xed\xa0\x80\"", `"\ud800"`, `"\udc00"`, `"a\ud800b"`, `"\ud800\u0041"`,
		`"\udc00\ud800"`, `"\ud800\ud800\udc00"`,
	} {
		if err := Check("list_cargo", with("list_cargo", "name", value), Produce, Look, Loot); !errors.Is(err, ErrBadArgument) {
			t.Errorf("%q: err=%v", value, err)
		}
	}
	for _, value := range []string{`"\ud83d\ude00"`, `"\\ud800"`, `"\u0041 \n \""`, "\"\ufffd\""} {
		if err := Check("list_cargo", with("list_cargo", "name", value), Produce, Look, Loot); err != nil {
			t.Errorf("%q: %v", value, err)
		}
	}
}
