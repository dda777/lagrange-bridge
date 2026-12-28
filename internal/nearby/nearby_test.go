package nearby

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dda777/lagrange-bridge/internal/allow"
)

// recorded is a reply of the live game with the names and the ids of the pilots
// replaced, and two ships of another reply added.
func recorded(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/list_nearby.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// jetCan is the reply of the live game with a can the pilot had jettisoned.
func jetCan(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/list_nearby_jetcan.json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func object(change map[string]any) string {
	o := map[string]any{
		"ball_id": "9223372036827610871", "category_id": 25, "category_name": "Asteroid", "distance": 599.6, "group_id": 5146,
		"group_name": "Carbonaceous Regoliths", "item_id": "9000000956000012868", "name": "Lampblack", "owner_id": 1,
		"owner_name": "Zz Pilot", "type_id": 97946, "type_name": "Lampblack",
	}
	for key, value := range change {
		if value == nil {
			delete(o, key)
		} else {
			o[key] = value
		}
	}
	text, _ := json.Marshal(o)
	return string(text)
}

func filter(t *testing.T, objects ...string) []Item {
	t.Helper()
	items, err := Filter([]byte(`{"count":1,"objects":[` + strings.Join(objects, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestOnlyWhatCanBePickedUpIsKept(t *testing.T) {
	items, err := Filter(recorded(t))
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for i, it := range items {
		kinds[it.Kind]++
		if i > 0 && it.Distance < items[i-1].Distance {
			t.Error("not sorted by distance")
		}
	}
	// Left out: two ships, a whole asteroid, debris still to be cut, a beacon and
	// a container somebody has emptied.
	if fmt.Sprint(kinds) != "map[ore:14 wreck:1]" {
		t.Errorf("%v", kinds)
	}
	if got := fmt.Sprintf("%+v", items[0]); got != "{ID:9223372036827610871 TypeID:97946 Name:Lampblack Kind:ore Distance:600}" {
		t.Error(got)
	}
	if last := items[len(items)-1]; last.Name != "Spilled Cargo" || last.Distance != 5030 {
		t.Errorf("%+v", last)
	}
}

// Whatever the game says about pilots and ships, none of it is in the result.
func TestNothingAboutOtherPilotsIsKept(t *testing.T) {
	raw := recorded(t)
	items, err := Filter(raw)
	if err != nil || len(items) == 0 {
		t.Fatal(items, err)
	}
	out, _ := json.Marshal(items)
	var reply struct{ Objects []map[string]any }
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	looked := 0
	for _, o := range reply.Objects {
		// The chunks of ore are named after their type.
		for _, key := range []string{"name", "owner_name", "owner_id", "item_id"} {
			secret := strings.TrimSuffix(fmt.Sprintf("%.0f", o[key]), "")
			if s, ok := o[key].(string); ok {
				secret = s
			}
			if secret == "" || secret == o["type_name"] {
				continue
			}
			looked++
			if strings.Contains(string(out), secret) {
				t.Errorf("%s %q is sent", key, secret)
			}
		}
		if o["category_name"] == "Ship" && (strings.Contains(string(out), o["ball_id"].(string)) || strings.Contains(string(out), o["type_name"].(string))) {
			t.Errorf("a ship is sent: %v", o["ball_id"])
		}
	}
	if looked < 30 {
		t.Errorf("only %d texts were looked for", looked)
	}
	var rows []map[string]any
	_ = json.Unmarshal(out, &rows)
	for _, row := range rows {
		if len(row) != 5 {
			t.Errorf("fields %v", row)
		}
	}
}

func TestKinds(t *testing.T) {
	for name, c := range map[string]struct {
		change map[string]any
		kind   string
	}{
		"ore":                 {nil, Ore},
		"another ore":         {map[string]any{"group_id": 5147, "group_name": "Silicate Regoliths"}, Ore},
		"a name in the group": {map[string]any{"group_name": "Zz Pilot Regoliths"}, ""},
		"a whole asteroid":    {map[string]any{"group_id": 5012, "group_name": "Asteroid"}, ""},
		"debris to cut":       {map[string]any{"group_id": 5133, "group_name": "Cuttable Container Debris"}, ""},
		"wreck":               {map[string]any{"category_id": 2, "group_id": 186, "group_name": "Wreck"}, Wreck},
		"container":           {map[string]any{"category_id": 11, "group_id": 306, "group_name": "Spawn Container"}, Container},
		"jettisoned cargo":    {map[string]any{"category_id": 2, "group_id": 12, "group_name": "Cargo Container"}, Container},
		"a beacon":            {map[string]any{"category_id": 2, "group_id": 885, "group_name": "Cosmic Anomaly"}, ""},
		"emptied":             {map[string]any{"category_id": 11, "group_id": 306, "emptied": true}, ""},
		"not known if empty":  {map[string]any{"category_id": 11, "group_id": 306, "emptied": "yes"}, ""},
		"ship":                {map[string]any{"category_id": 6, "group_id": 5128, "group_name": "Modular"}, ""},
		"ship among ore":      {map[string]any{"category_id": 6}, ""},
		"group of another":    {map[string]any{"category_id": 6, "group_id": 186}, ""},
		"no category":         {map[string]any{"category_id": nil}, ""},
		"no id":               {map[string]any{"ball_id": nil}, ""},
		"an odd id":           {map[string]any{"ball_id": "Zz Pilot"}, ""},
		"no type":             {map[string]any{"type_id": nil}, ""},
		"no distance":         {map[string]any{"distance": nil}, ""},
		"behind you":          {map[string]any{"distance": -1}, ""},
		"too far":             {map[string]any{"distance": Radius + 1}, ""},
	} {
		items := filter(t, object(c.change))
		if (len(items) == 1) != (c.kind != "") || len(items) == 1 && items[0].Kind != c.kind {
			t.Errorf("%s: %+v", name, items)
		}
	}
}

// A reply of 28.12.2026: the can of ore the pilot had thrown out was missing from the page.
func TestAJettisonedCanIsKept(t *testing.T) {
	items, err := Filter(jetCan(t))
	if out, _ := json.Marshal(items); err != nil || string(out) != `[{"id":"9223372036823060604","typeId":23,"name":"Cargo Container","kind":"container","distance":30}]` {
		t.Errorf("%s %v", out, err)
	}
	if Command(Container) != "loot" {
		t.Error(Command(Container))
	}
}

func TestDocked(t *testing.T) {
	for raw, want := range map[string]string{
		`{"approach":null,"docked":true,"docking_mode":false,"gap":null,"magnet":null,"target_id":null,"tilt_degrees":null}`: "true",
		`{"docked":false,"target_id":"9223372036823112205"}`:                                                                 "false",
		`{}`: "null", `x`: "null", `[]`: "null", `{"docked":null}`: "null", `{"docked":"Zz Pilot"}`: "null", `{"docked":1}`: "null",
	} {
		if got, _ := json.Marshal(Docked([]byte(raw))); string(got) != want {
			t.Errorf("%s: %s", raw, got)
		}
	}
}

func TestTheListIsBounded(t *testing.T) {
	var objects []string
	for i := range 150 {
		objects = append(objects, object(map[string]any{"ball_id": 1000 + i, "distance": 5000 - i, "type_name": strings.Repeat("я", 200)}))
	}
	items := filter(t, append(objects, objects...)...)
	if len(items) == 0 || len(items) > MaxItems || items[0].Distance != 4860 {
		t.Fatalf("%d %+v", len(items), items[0])
	}
	if out, _ := json.Marshal(items); len(out) > MaxBytes {
		t.Errorf("%d bytes", len(out))
	}
	seen := map[string]bool{}
	for _, it := range items {
		if seen[it.ID] || len([]rune(it.Name)) > 64 {
			t.Errorf("%+v", it)
		}
		seen[it.ID] = true
	}
	objects = nil
	for i := range 150 {
		objects = append(objects, object(map[string]any{"ball_id": 1000 + i}))
	}
	if items := filter(t, objects...); len(items) != MaxItems {
		t.Errorf("%d", len(items))
	}
}

// Rounding never brings an object into reach or takes it out.
func TestReach(t *testing.T) {
	for distance, within := range map[float64]bool{0: true, 2499.2: true, 2500: true, 2500.01: false, 2501: false} {
		if it := filter(t, object(map[string]any{"distance": distance}))[0]; (it.Distance <= Reach) != within {
			t.Errorf("%v: %+v", distance, it)
		}
	}
}

func TestAReplyThatIsNoList(t *testing.T) {
	for _, raw := range []string{``, `[]`, `{}`, `{"objects":null}`, `{"objects":{}}`} {
		if _, err := Filter([]byte(raw)); err == nil {
			t.Errorf("%q", raw)
		}
	}
	if items := filter(t, `7`, `null`, `{}`); items == nil || len(items) != 0 {
		t.Errorf("%v", items)
	}
}

func TestTheReadingNamesNoShips(t *testing.T) {
	if err := allow.Check("list_nearby", Args(), allow.Look); err != nil {
		t.Error(err)
	}
}

// The game has never carried out a loot here: that reply is made up after the
// description of the command. The one of list_container was recorded on 28.12.2026.
func TestResults(t *testing.T) {
	game := func(detail string) string {
		return `{"code":-32000,"data":{"code":"game_error","detail":` + detail + `},"message":"Zz Pilot's box, C:\\Users\\me"}`
	}
	for name, c := range map[string]struct{ command, reply, want string }{
		"take":             {"take", `{"ball_id":"9223372036828392761","issued":true,"pending":false,"type_name":"Greenstone"}`, `{}`},
		"take, on its way": {"take", `{"issued":true,"pending":true,"type_name":"Zz Pilot"}`, `{"pending":true}`},
		"gone":             {"take", game(`{"reason":"unknown_object"}`), `{}`},
		"loot":             {"loot", `{"items":[{"name":"Zz Pilot"}],"taken":[{"type_name":"x"},{}],"containers":[{"name":"Zz bin"}]}`, `{"taken":2}`},
		"loot, a full hold": {"loot", `{"taken":[{}],"cargo_full":true,"prompt_id":77}`,
			`{"cargo_full":true,"prompt":true,"taken":1}`},
		"loot, no box":      {"loot", `{"taken":[],"pending":true,"cargo_full":true,"prompt_id":null}`, `{"pending":true,"cargo_full":true,"taken":0}`},
		"not one unit fits": {"loot", game(`{"reason":"cargo_full","prompt_id":"77"}`), `{"prompt":true}`},
		"a prompt before":   {"loot", game(`{"reason":"blocked_by_prompt"}`), `{"prompt":true}`},
		"why it refused":    {"loot", game(`{"reason":"refused","game_reason":"NotEnoughSpace_1"}`), `{"game_reason":"NotEnoughSpace_1"}`},
		"a text for a code": {"loot", game(`{"reason":"refused","game_reason":"Zz Pilot says no"}`), `{}`},
		"no JSON":           {"take", `x`, `{}`},
		"content": {"list_container", `{"name":"Zz Named","items":[{"item_id":5,"type_id":96713,"type_name":"Silica","quantity":10.5,"volume":2.25,"is_fuel":false,"owner":"Zz Pilot"},{"type_id":1,"quantity":-1},{"type_id":"x"},7]}`,
			`{"items":[{"type_id":96713,"type_name":"Silica","quantity":10.5,"volume":2.25},{"type_id":1,"type_name":""}],"left_out":2}`},
		"content, recorded": {"list_container", `{"ball_id":"9223372036823060604","items":[{"is_fuel":false,"item_id":1000004279403,"quantity":6,"type_id":97939,"type_name":"Greenstone","unit":"units","volume":6.0}]}`,
			`{"items":[{"type_id":97939,"type_name":"Greenstone","quantity":6,"volume":6}]}`},
		"empty":              {"list_container", `{"items":[]}`, `{"items":[]}`},
		"content not listed": {"list_container", `{"stacks":[]}`, `{}`},
		"content, docked":    {"list_container", game(`{"reason":"docked"}`), `{}`},
		"content refused":    {"list_container", game(`{"reason":"too_far"}`), `{}`},
	} {
		if got := string(Result(c.command, []byte(c.reply))); got != c.want {
			t.Errorf("%s:\n %s\nwant\n %s", name, got, c.want)
		}
	}
	rows := `{"items":[` + strings.TrimSuffix(strings.Repeat(`{"type_id":1},`, 300), ",") + `]}`
	var got struct {
		Items   []any
		LeftOut int `json:"left_out"`
	}
	if json.Unmarshal(Result("list_container", []byte(rows)), &got) != nil || len(got.Items) != MaxItems || got.LeftOut != 200 {
		t.Errorf("%d %d", len(got.Items), got.LeftOut)
	}
}

func TestReasons(t *testing.T) {
	for reason, want := range map[string]string{"too_far": "too_far", "docked": "docked", "": "", "Zz Pilot": "other", "a b": "other", strings.Repeat("a", 41): "other", "x\n": "other"} {
		if got := Reason(reason); got != want {
			t.Errorf("%q: %q", reason, got)
		}
	}
}

// The replies of loot were never recorded: a field of another type than assumed
// is left out, and the rest is still told.
func TestAFieldOfAnotherTypeDoesNotLoseTheOthers(t *testing.T) {
	for raw, want := range map[string]string{
		`{"taken":{"items":[]},"cargo_full":true,"prompt_id":5}`:              `{"cargo_full":true,"prompt":true}`,
		`{"taken":3,"items":4,"cargo_full":true,"pending":"no"}`:              `{"cargo_full":true}`,
		`{"cargo_full":"yes","pending":true,"prompt_id":"7"}`:                 `{"pending":true,"prompt":true}`,
		`{"data":{"detail":{"reason":5,"game_reason":"Full","prompt_id":1}}}`: `{"prompt":true,"game_reason":"Full"}`,
		`{"data":"x","cargo_full":true,"reason":["a"],"game_reason":{"a":1}}`: `{"cargo_full":true}`,
		`[1]`: `{}`,
	} {
		if got := string(Result("loot", []byte(raw))); got != want {
			t.Errorf("%s: %s", raw, got)
		}
	}
	if got := string(Result("list_container", []byte(`{"items":5}`))); got != `{}` {
		t.Error(got)
	}
}
