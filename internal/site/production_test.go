package site

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func body(t *testing.T, r *http.Request) string {
	t.Helper()
	var reader io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return ""
		}
		reader = z
	}
	data, _ := io.ReadAll(reader)
	return string(data)
}

func TestPostStateReadsProduction(t *testing.T) {
	full := &Production{State: "running", Mode: "local", Excluded: []string{"7"}, Resume: 3, Goal: "1700"}
	for reply, want := range map[string]*Production{
		`{"pollMs":15000}`: nil,
		`{"pollMs":15000,"production":{"state":"running","mode":"local","excluded":["7"],"resume":3,"goal":"1700","holdStartsMs":0}}`: full,
		`{"pollMs":15000,"production":{"state":"paused","mode":"server","excluded":[],"holdStartsMs":179250}}`:                        {HoldStartsMs: 179250, State: "paused", Mode: "server", Excluded: []string{}},
		`{"pollMs":15000,"production":{"state":"idle","mode":"local","excluded":[],"resume":0,"goal":null,"holdStartsMs":0}}`:         {State: "idle", Mode: "local", Excluded: []string{}},
		// Not understood: nothing is allowed, and the snapshot was taken all the same.
		`{"pollMs":15000,"production":{"state":"running","mode":"local","resume":-1,"holdStartsMs":0}}`: nil,
		// Whether jobs may be started is not said, or not in a form that is known.
		`{"pollMs":15000,"production":{"state":"running","mode":"local","excluded":[],"resume":0}}`:                       nil,
		`{"pollMs":15000,"production":{"state":"running","mode":"local","excluded":[],"resume":0,"holdStartsMs":null}}`:   nil,
		`{"pollMs":15000,"production":{"state":"running","mode":"local","excluded":[],"resume":0,"holdStartsMs":-5}}`:     nil,
		`{"pollMs":15000,"production":{"state":"running","mode":"local","excluded":[],"resume":0,"holdStartsMs":"soon"}}`: nil,
		`{"pollMs":15000,"production":{"state":5,"holdStartsMs":0}}`:                                                      nil,
		`{"pollMs":15000,"production":null}`: nil,
	} {
		c := fakeSite(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, reply) })
		got, err := c.PostState(context.Background(), "t", Snapshot{})
		if err != nil || got.PollMs != 15000 || !reflect.DeepEqual(got.Production, want) {
			t.Errorf("%s: %+v %v", reply, got.Production, err)
		}
	}
}

func TestProductionRequests(t *testing.T) {
	var path, got, token string
	answer := `{"ok":true}`
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		path, got, token = r.URL.Path, body(t, r), r.Header.Get("Authorization")
		io.WriteString(w, answer)
	})
	ctx := context.Background()
	check := func(err error, wantPath, wantBody string) {
		t.Helper()
		if err != nil || path != wantPath || got != wantBody || token != "Bearer tok" {
			t.Errorf("%v %s %s", err, path, got)
		}
	}
	answer = `{"ok":true,"stored":1,"skipped":1}`
	reply, err := c.PostDecisions(ctx, "tok", []Decision{{At: 5, Kind: "started", ModuleID: "7", Recipe: "Lens", RecipeID: "349", Runs: 2, Text: "started"}, {At: 6, Kind: "no_plan", Text: "x"}})
	check(err, "/bridge/decisions", `{"decisions":[{"at":5,"kind":"started","moduleId":"7","recipe":"Lens","recipeId":"349","runs":2,"text":"started"},{"at":6,"kind":"no_plan","text":"x"}]}`)
	if reply.Stored != 1 || reply.Skipped != 1 {
		t.Errorf("%+v", reply)
	}
	answer = `{"ok":true}`
	check(c.PostResult(ctx, "tok", "AAAAAAAAAAAAAAAAAAAAAA", CallResult{Reply: json.RawMessage(`{}`), Kind: "expired"}),
		"/bridge/calls/AAAAAAAAAAAAAAAAAAAAAA/result", `{"reply":{},"kind":"expired"}`)
	answer = `{"printOrder":[]}`
	plan, err := c.Plan(ctx, "tok", json.RawMessage(`{"items":[]}`), json.RawMessage(`{"modules":[]}`))
	check(err, "/bridge/plan", `{"cargo":{"items":[]},"industry":{"modules":[]},"refine":true}`)
	if string(plan) != answer {
		t.Errorf("%s", plan)
	}
	path = ""
	if err := c.PostResult(ctx, "tok", "../state", CallResult{Reply: json.RawMessage(`{}`), Kind: "ok"}); err == nil || path != "" {
		t.Error("an id became a path", path)
	}
}

// A pilot names his containers, and the game may name owners anywhere.
func TestAPlanRequestCarriesOnlyWhatThePlannerReads(t *testing.T) {
	var got string
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		got = body(t, r)
		io.WriteString(w, `{"printOrder":[]}`)
	})
	const foreign = `"owner_name":"Zz Owner","owner_id":4100000000001,"location":{"name":"Zz Ship"}`
	cargo := `{` + foreign + `,"containers":[{"container_id":4100000000003,"name":"Zz Box","capacity":1,"used":0,"free":1,"dedicated":false}],
		"items":[{` + foreign + `,"item_id":11,"container_id":4100000000003,"type_id":2,"type_name":"Lens","quantity":5.5,"unit":"kg","volume":1},{"item_id":"9223372036854775807","type_id":3,"quantity":1}]}`
	industry := `{` + foreign + `,"modules":[{` + foreign + `,"module_id":7,"name":"","online":true,"job":{` + foreign + `,"job_id":9,"recipe":"Lens","recipe_id":1,"state":"running","runs":5,"seconds_left":12.5,"started_by_you":true,"consumed":[{"name":"Zz Box"}],"makes":[{` + foreign + `,"type_id":2,"type_name":"Lens","quantity":5}]}},{"module_id":8,"name":"Printer","online":true,"job":null}]}`
	if _, err := c.Plan(context.Background(), "tok", json.RawMessage(cargo), json.RawMessage(industry)); err != nil {
		t.Fatal(err)
	}
	want := `{"cargo":{"items":[{"item_id":11,"quantity":5.5,"type_id":2,"type_name":"Lens","unit":"kg"},{"item_id":"9223372036854775807","quantity":1,"type_id":3}]},` +
		`"industry":{"modules":[{"job":{"job_id":9,"makes":[{"quantity":5,"type_id":2,"type_name":"Lens"}],"recipe":"Lens","recipe_id":1,"runs":5,"seconds_left":12.5,"started_by_you":true,"state":"running"},"module_id":7,"name":"","online":true},{"job":null,"module_id":8,"name":"Printer","online":true}]},"refine":true}`
	if got != want {
		t.Errorf("sent\n%s\nwant\n%s", got, want)
	}
	got = ""
	if _, err := c.Plan(context.Background(), "tok", json.RawMessage(cargo), json.RawMessage(`{"modules":3}`)); err == nil || got != "" {
		t.Errorf("%v, sent %s", err, got)
	}
}

func TestResultsThatDoNotFitAreNotSent(t *testing.T) {
	sent := 0
	c := fakeSite(t, func(w http.ResponseWriter, _ *http.Request) { sent++; io.WriteString(w, `{}`) })
	var noise strings.Builder
	rnd := rand.New(rand.NewSource(1))
	for range 60_000 {
		fmt.Fprintf(&noise, "%08x", rnd.Uint32())
	}
	for name, text := range map[string]string{"compressed": noise.String(), "plain": strings.Repeat("x", 1<<20)} {
		reply, _ := json.Marshal(map[string]string{"a": text})
		if err := c.PostResult(context.Background(), "t", "id", CallResult{Reply: reply, Kind: "ok"}); !errors.Is(err, ErrTooLarge) || sent != 0 {
			t.Errorf("%s: %v, %d sent", name, err, sent)
		}
	}
	reply, _ := json.Marshal(map[string]string{"a": strings.Repeat("x", 900_000)})
	if err := c.PostResult(context.Background(), "t", "id", CallResult{Reply: reply, Kind: "ok"}); err != nil || sent != 1 {
		t.Error(err, sent)
	}
}

func TestStreamGoesOnFromTheLastCall(t *testing.T) {
	var ids []string
	c := fakeSite(t, func(w http.ResponseWriter, r *http.Request) {
		ids = append(ids, r.Header.Get("Last-Event-ID"))
		switch len(ids) {
		case 1:
			io.WriteString(w, "event: hello\ndata: {}\n\nid: call_1\nevent: call\ndata: {}\n\nevent: poll\ndata: {}\n\n")
		case 2:
			io.WriteString(w, "id: bad id\x01\nevent: call\ndata: {}\n\n")
		}
	})
	for range 3 {
		if err := c.Stream(context.Background(), "t", func(ServerEvent) {}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"", "call_1", "call_1"}; !slices.Equal(ids, want) {
		t.Errorf("%q", ids)
	}
}

type tokens struct {
	list    []string
	refused []string
}

func (s *tokens) Token(context.Context) (string, error) { return s.list[0], nil }
func (s *tokens) Invalidate(access string) {
	s.refused = append(s.refused, access)
	s.list = s.list[1:]
}

func TestWithTokenRefreshesOnce(t *testing.T) {
	for name, c := range map[string]struct {
		statuses []int
		used     []string
		status   int
	}{
		"fine":         {[]int{0}, []string{"a"}, 0},
		"refreshed":    {[]int{401, 0}, []string{"a", "b"}, 0},
		"refused":      {[]int{401, 401}, []string{"a", "b"}, 401},
		"another code": {[]int{403}, []string{"a"}, 403},
	} {
		var used []string
		err := WithToken(context.Background(), &tokens{list: []string{"a", "b", "c"}}, func(token string) error {
			used = append(used, token)
			if status := c.statuses[len(used)-1]; status != 0 {
				return &APIError{Status: status}
			}
			return nil
		})
		if StatusOf(err) != c.status || !slices.Equal(used, c.used) {
			t.Errorf("%s: %v %q", name, err, used)
		}
	}
}

func TestProductionSaysWhyItStopped(t *testing.T) {
	p := parseProduction(json.RawMessage(`{"state":"paused","mode":"local","excluded":[],"resume":1,"resumedAt":5,"goal":"17","pausedBy":"goal","pausedSource":"link","waiting":[{"reason":"budget","recipe":"Capacitor","at":1700000000000}],"holdStartsMs":0}`))
	if p == nil || p.PausedBy != "goal" || p.PausedSource != "link" || len(p.Waiting) != 1 || p.Waiting[0] != (Waiting{Reason: "budget", Recipe: "Capacitor"}) {
		t.Errorf("%+v", p)
	}
	if p := parseProduction(json.RawMessage(`{"state":"running","mode":"local","pausedBy":null,"pausedSource":null,"waiting":[],"holdStartsMs":0}`)); p == nil || p.PausedBy != "" {
		t.Errorf("%+v", p)
	}
}

func TestHoldForNeverRunsOver(t *testing.T) {
	for ms, want := range map[int64]time.Duration{-1: 0, 0: 0, 180_000: 3 * time.Minute, 1 << 62: maxHoldStarts} {
		if got := HoldFor(ms); got != want {
			t.Errorf("%d: %v", ms, got)
		}
	}
}
