package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/site"
)

const second = time.Second

func TestThreeTicksReadCargoOnce(t *testing.T) {
	h := newHarness(t)
	h.tick()
	if h.wait() != 15*second || h.wait() != 15*second {
		t.Error("interval")
	}
	if h.site.count() != 3 || h.game.count("list_industry") != 3 || h.game.count("list_cargo") != 1 || h.game.count("get_ship_state") != 1 {
		t.Errorf("%d posts, calls %v", h.site.count(), h.game.calls)
	}
	s := h.site.last(t)
	if s.V != 1 || s.Game != "running" || s.Bridge.Engine != "none" || s.Bridge.Version != "1.0" || s.Industry == nil || s.Cargo != nil || !s.CargoSame || s.At != h.clock.Now().UnixMilli() {
		t.Errorf("%+v", s)
	}
	if *s.CargoAt != s.At-30_000 || *s.IndustryAt != s.At || len(s.Events) != 0 {
		t.Errorf("cargoAt %d industryAt %d", *s.CargoAt, *s.IndustryAt)
	}
	h.wait()
	h.wait()
	if h.game.count("list_cargo") != 2 {
		t.Error("cargo is not read again after 60 s")
	}
}

func TestCargoFailureKeepsThePreviousCargo(t *testing.T) {
	h := newHarness(t)
	h.tick()
	first := h.site.last(t)
	h.game.set("list_cargo", pipeError)
	for range 3 {
		h.wait()
	}
	h.wait()
	s := h.site.last(t)
	if h.site.count() != 5 || s.Game != "running" || s.Cargo != nil || !s.CargoSame || *s.CargoAt != *first.CargoAt || *s.IndustryAt != s.At {
		t.Errorf("%d posts, %+v", h.site.count(), s)
	}
	if got := h.until(31 * second); !slices.Equal(got, []time.Duration{30 * second}) {
		t.Errorf("no backoff: read after %v", got)
	}
}

// until runs cycles for d and gives the times, from its start, of the
// list_industry calls.
func (h *harness) until(d time.Duration) (reads []time.Duration) {
	h.t.Helper()
	start := h.clock.Now()
	for n := h.game.count("list_industry"); h.loop.nextTick.Sub(start) <= d; {
		h.wait()
		if now := h.game.count("list_industry"); now != n {
			n = now
			reads = append(reads, h.clock.Now().Sub(start))
		}
	}
	return reads
}

func TestIndustryFailureBacksOffAndKeepsTheSiteInformed(t *testing.T) {
	h := newHarness(t)
	h.tick()
	good := h.site.last(t)
	h.game.set("list_industry", pipeError)
	h.wait()
	last := h.clock.Now()
	// Reads at 30, 90, 210 and 330 s: backoffs of 30, 60, 120 and 120 s.
	var reads []time.Duration
	start := h.clock.Now()
	for h.loop.nextTick.Sub(start) <= 330*second {
		calls, posts := len(h.game.calls), h.site.count()
		h.wait()
		at := h.clock.Now()
		if len(h.game.calls) != calls {
			reads = append(reads, at.Sub(start))
		}
		s := h.site.last(t)
		if h.site.count() != posts+1 || at.Sub(last) > 20*second {
			t.Fatalf("no post for %v at %v", at.Sub(last), at.Sub(start))
		}
		last = at
		if s.Game != "running" || s.At != at.UnixMilli() || *s.IndustryAt != *good.IndustryAt || !bytes.Equal(s.Industry, good.Industry) || s.Cargo != nil || !s.CargoSame || *s.CargoAt != *good.CargoAt || s.Ship == nil {
			t.Fatalf("%+v", s)
		}
	}
	// Each failed reading is followed by a `list` and then list_industry.
	if !slices.Equal(reads, []time.Duration{30 * second, 90 * second, 210 * second, 330 * second}) {
		t.Errorf("reads at %v", reads)
	}
	h.game.set("list_industry", industry("", ""))
	h.until(120 * second)
	h.game.set("list_industry", pipeError)
	h.wait()
	if got := h.until(31 * second); !slices.Equal(got, []time.Duration{30 * second}) {
		t.Errorf("the backoff is not reset by success: %v", got)
	}
}

func TestFailureBeforeTheFirstReadingSendsNoIndustry(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", pipeError)
	h.tick()
	s := h.site.last(t)
	if s.Game != "closed" || s.Industry != nil || s.IndustryAt != nil {
		t.Errorf("%+v", s)
	}
}

func TestNotPairedResendsTheLastReadingAsClosed(t *testing.T) {
	h := newHarness(t)
	h.tick()
	good := h.site.last(t)
	h.game.set("list_industry", notPaired)
	h.wait()
	calls := len(h.game.calls)
	for range 3 {
		h.wait()
		s := h.site.last(t)
		if s.Game != "closed" || *s.IndustryAt != *good.IndustryAt || *s.CargoAt != *good.CargoAt || s.At == *good.IndustryAt {
			t.Errorf("%+v", s)
		}
	}
	// One reading in these 45 s, the retry after 30.
	if len(h.game.calls) != calls+1 || h.site.count() != 5 {
		t.Errorf("%d posts, calls %v", h.site.count(), h.game.calls)
	}
}

func TestPollDuringBackoffPostsWithoutCallingTheGame(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.game.set("list_industry", pipeError)
	h.wait()
	calls := len(h.game.calls)
	h.clock.advance(6 * second)
	h.poll()
	if h.site.count() != 3 || len(h.game.calls) != calls {
		t.Errorf("%d posts, calls %v", h.site.count(), h.game.calls)
	}
}

func TestJobEventsReadCargoAtOnce(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", industry("running", "10"))
	h.tick()
	h.game.set("list_industry", industry("ready", "10"))
	h.wait()
	s := h.site.last(t)
	if h.game.count("list_cargo") != 2 || h.game.count("get_ship_state") != 2 || !slices.Equal(eventKinds(s), []string{"job_ready"}) {
		t.Fatalf("calls %v, events %v", h.game.calls, eventKinds(s))
	}
	want := map[string]any{"module": "Printer", "recipe": "Lens", "recipeId": "1", "runs": 5}
	if !maps.Equal(s.Events[0].Data, want) || s.Events[0].At != s.At {
		t.Errorf("%+v", s.Events[0])
	}
	h.wait()
	if len(h.site.last(t).Events) != 0 {
		t.Error("sent twice")
	}
}

func TestOnlyFourShipFieldsLeave(t *testing.T) {
	h := newHarness(t)
	h.tick()
	body, err := json.Marshal(h.site.last(t))
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Ship map[string]any `json:"ship"`
	}
	json.Unmarshal(body, &s)
	want := map[string]any{"name": "Test Forge", "typeName": "Creation", "inSpace": true, "berthed": false}
	if !maps.Equal(s.Ship, want) {
		t.Errorf("%v", s.Ship)
	}
	for _, secret := range []string{"solar_system_id", "position", "ball_id", "ship_item_id", "30000001", "9223372036854775002", "750000000001"} {
		if bytes.Contains(body, []byte(secret)) {
			t.Errorf("%s is sent", secret)
		}
	}
}

func TestShipStrings(t *testing.T) {
	ship, ok := shipFrom(json.RawMessage(`{"ship_name":null,"type_name":"` + strings.Repeat("я", 80) + `","in_space":false,"berthed":true}`))
	if !ok || ship.Name != nil || *ship.TypeName != strings.Repeat("я", 64) || ship.InSpace || !ship.Berthed {
		t.Errorf("%+v", ship)
	}
	if _, ok := shipFrom(json.RawMessage(`[]`)); ok {
		t.Error("accepted")
	}
}

func TestClosedGameIsNotCalled(t *testing.T) {
	h := newHarness(t)
	h.game.setClients(0)
	h.tick()
	if h.wait() != 15*second {
		t.Error("interval")
	}
	s := h.site.last(t)
	if h.site.count() != 2 || len(h.game.calls) != h.game.count("list") || s.Game != "closed" || s.Industry != nil || s.Cargo != nil || s.Ship != nil || s.IndustryAt != nil || s.CargoAt != nil || len(s.Events) != 0 {
		t.Errorf("calls %v, %+v", h.game.calls, s)
	}
	if starts, _, _ := h.events.state(); starts != 0 {
		t.Error("events subscribed")
	}
	h.game.setClients(1)
	h.wait()
	if got := eventKinds(h.site.last(t)); !slices.Equal(got, []string{"game_opened"}) {
		t.Errorf("%v", got)
	}
	// no_client from a read means closed as well.
	h.game.set("list_industry", noClient)
	h.wait()
	s = h.site.last(t)
	if s.Game != "closed" || s.Industry != nil || !slices.Equal(eventKinds(s), []string{"game_closed"}) {
		t.Errorf("%+v", s)
	}
	if _, live, _ := h.events.state(); live != 0 {
		t.Error("the event stream lives on")
	}
}

func TestNotPairedIsAskedEveryThirtySeconds(t *testing.T) {
	for _, code := range []string{"not_paired", "scope_denied", "protocol_mismatch"} {
		h := newHarness(t)
		h.game.set("list_industry", `{"code":"`+code+`"}`)
		h.tick()
		if got := h.until(100 * second); !slices.Equal(got, []time.Duration{30 * second, 60 * second, 90 * second}) {
			t.Errorf("%s: read after %v", code, got)
		}
		if h.game.count("list_cargo") != 0 || h.site.last(t).Game != "closed" || !strings.Contains(h.loop.status.Game, code) {
			t.Errorf("%s: %q, calls %v", code, h.loop.status.Game, h.game.calls)
		}
		h.game.set("list_industry", industry("", ""))
		if got := h.until(40 * second); len(got) == 0 || h.loop.status.Game != "running" || h.site.last(t).Game != "running" {
			t.Errorf("%s: not resumed: %v, %q", code, got, h.loop.status.Game)
		}
		if n := strings.Count(h.log.String(), "game: cannot read the game: "+code); n != 1 {
			t.Errorf("%s: said %d times:\n%s", code, n, h.log.String())
		}
	}
}

func TestTooLargeSnapshotDropsCargo(t *testing.T) {
	h := newHarness(t)
	h.site.fail = []error{site.ErrTooLarge}
	h.tick()
	h.wait()
	s := h.site.last(t)
	if h.site.count() != 1 || s.Cargo != nil || !s.CargoDropped || s.CargoAt != nil || s.Industry == nil {
		t.Errorf("%d posts, %+v", h.site.count(), s)
	}
	h.game.set("list_cargo", `{"items":[]}`)
	for range 4 {
		h.wait()
	}
	s = h.site.last(t)
	small := func(p site.Snapshot) bool { return !p.CargoDropped && string(p.Cargo) == `{"items":[]}` }
	if s.CargoDropped || !s.CargoSame || !slices.ContainsFunc(h.site.posts, small) {
		t.Errorf("smaller cargo is not sent: %+v", s)
	}
}

// hugeCargo aggregates to more than a snapshot may hold.
func hugeCargo() string {
	long := func(n int) string { return strings.Repeat("<", n) }
	rows := make([]string, maxCargoRows+1)
	for i := range rows {
		rows[i] = fmt.Sprintf(`{"type_id":%d,"type_name":"%s","quantity":1,"unit":"%s"}`, i+1, long(64), long(16))
	}
	return `{"items":[` + strings.Join(rows, ",") + `]}`
}

func TestHugeCargoIsDroppedBeforeSending(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_cargo", hugeCargo())
	h.tick()
	s := h.site.last(t)
	if len(h.site.attempts) != 1 || s.Cargo != nil || !s.CargoDropped {
		t.Errorf("%d attempts", len(h.site.attempts))
	}
	if n := strings.Count(h.log.String(), "more than 2000 types"); n != 1 {
		t.Errorf("%d notes: %s", n, h.log.String())
	}
}

func TestCargoIsSentAsTotalsPerType(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_cargo", `{"containers":[{"container_id":730000000001,"name":"My secret"}],"items":[
		{"type_id":7,"type_name":"Ore","quantity":2,"unit":"kg","item_id":720000000001,"container_id":730000000001},
		{"type_id":7,"type_name":"Ore","quantity":3,"unit":"kg","item_id":720000000002},
		{"type_name":"Junk","quantity":3},{"type_id":8}]}`)
	h.tick()
	if got := string(h.site.last(t).Cargo); got != `{"items":[{"type_id":7,"type_name":"Ore","quantity":5,"unit":"kg"}]}` {
		t.Error(got)
	}
	if n := strings.Count(h.log.String(), "skipped 2 rows"); n != 1 {
		t.Errorf("%d notes: %s", n, h.log.String())
	}
}

func TestUnreadableCargoKeepsThePreviousOne(t *testing.T) {
	h := newHarness(t)
	h.tick()
	first := h.site.last(t)
	h.game.set("list_cargo", `{"other":1}`)
	for range 4 {
		h.wait()
	}
	s := h.site.last(t)
	if s.CargoAt == nil || *s.CargoAt != *first.CargoAt || s.Game != "running" || h.loop.backoff != 0 || h.game.count("list_cargo") != 2 {
		t.Errorf("%+v, %d reads", s, h.game.count("list_cargo"))
	}
	if !strings.Contains(h.log.String(), "no list of items") {
		t.Error(h.log.String())
	}
}

// sentFull tells whether s carries the cargo itself; the other way is to say
// that it is unchanged.
func (h *harness) sentFull(s site.Snapshot) bool {
	h.t.Helper()
	full := s.Cargo != nil
	if s.CargoAt == nil || full == s.CargoSame || s.CargoDropped {
		h.t.Fatalf("cargo %s, cargoSame %v, cargoDropped %v, cargoAt %v", s.Cargo, s.CargoSame, s.CargoDropped, s.CargoAt)
	}
	return full
}

// next runs a cycle and tells whether it sent the cargo itself.
func (h *harness) next() bool {
	h.t.Helper()
	h.wait()
	return h.sentFull(h.site.last(h.t))
}

func TestCargoIsSentOnlyWhenItChanged(t *testing.T) {
	h := newHarness(t)
	h.tick()
	if !h.sentFull(h.site.last(t)) {
		t.Fatal("the first post has no cargo")
	}
	start := h.clock.Now().UnixMilli()
	for i := 1; i <= 8; i++ {
		if h.next() {
			t.Fatalf("post %d repeats the cargo", i)
		}
		// cargoAt is the time of the reading that found it unchanged.
		if got, want := *h.site.last(t).CargoAt, start+int64(i/4)*60_000; got != want {
			t.Errorf("post %d: cargoAt %d, want %d", i, got-start, want-start)
		}
	}
	h.game.set("list_cargo", `{"items":[{"type_id":1,"quantity":1}]}`)
	var full []bool
	for range 5 {
		full = append(full, h.next())
	}
	if !slices.Equal(full, []bool{false, false, false, true, false}) {
		t.Errorf("after a change: %v", full)
	}
}

func TestCargoIsSentWhenTheSiteAsks(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.site.needCargo = true
	if h.next() || !h.next() || h.next() {
		t.Error("needCargo does not bring the cargo once")
	}
	// Also when asked in reply to a post that had it.
	h.site.needCargo = true
	h.wait()
	h.site.needCargo = true
	if !h.next() || !h.next() || h.next() {
		t.Error("needCargo in reply to a full post is lost")
	}
}

func TestCargoIsSentUntilTheSiteTakesIt(t *testing.T) {
	refused := &site.NetworkError{Host: "test", Err: errors.New("refused")}
	h := newHarness(t)
	h.site.fail = []error{refused}
	h.tick()
	if !h.next() || h.next() {
		t.Error("cargo of a failed first post")
	}
	// The site may have taken B although its reply was lost, so going back to A
	// has to send A again.
	a := fixture("list_cargo")
	h.game.set("list_cargo", `{"items":[]}`)
	h.wait()
	h.wait()
	h.site.fail = []error{refused}
	posts := h.site.count()
	h.wait()
	if h.site.count() != posts || len(h.site.fail) != 0 {
		t.Fatal("the post with the new cargo did not fail")
	}
	h.game.set("list_cargo", a)
	h.clock.advance(time.Minute)
	h.tick()
	if !h.sentFull(h.site.last(t)) {
		t.Error("cargoSame after a failed post of other cargo")
	}
}

func TestUnchangedCargoIsSentEveryTenMinutes(t *testing.T) {
	for _, pollMs := range []int{15_000, 45_000, 120_000} {
		h := newHarness(t)
		h.site.pollMs = pollMs
		h.tick()
		start := h.clock.Now()
		full := []time.Duration{0}
		for h.clock.Now().Sub(start) < 25*time.Minute {
			if h.next() {
				full = append(full, h.clock.Now().Sub(start))
			}
		}
		for i := 1; i < len(full); i++ {
			if gap := full[i] - full[i-1]; gap > 10*time.Minute || gap < 8*time.Minute {
				t.Errorf("poll %d ms: full cargo at %v", pollMs, full)
			}
		}
		if len(full) != 3 {
			t.Errorf("poll %d ms: full cargo at %v", pollMs, full)
		}
	}
}

func TestCargoIsSentAgainAfterTheGameClosed(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.game.set("list_industry", noClient)
	h.wait()
	if s := h.site.last(t); s.Cargo != nil || s.CargoSame || s.CargoAt != nil {
		t.Errorf("%+v", s)
	}
	h.game.set("list_industry", industry("", ""))
	if !h.next() {
		t.Error("no cargo after the game was closed")
	}
}

func TestCargoIsSentAgainAfterSomeDidNotFit(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.game.set("list_cargo", hugeCargo())
	for range 4 {
		h.wait()
	}
	if !h.site.last(t).CargoDropped {
		t.Fatal("not dropped")
	}
	h.game.set("list_cargo", fixture("list_cargo"))
	for range 3 {
		h.wait()
	}
	if !h.next() {
		t.Error("cargoSame after the site was told that the cargo did not fit")
	}
}

func TestSteadySnapshotIsSmall(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", fixture("list_industry"))
	h.tick()
	full := h.site.last(t)
	if h.next() {
		t.Fatal("cargo sent twice")
	}
	same, err := json.Marshal(h.site.last(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("list_cargo reply %d bytes, totals %d bytes, cargoSame snapshot %d bytes", len(fixture("list_cargo")), len(full.Cargo), len(same))
	if len(full.Cargo) >= 10_000 || len(same) >= 4_000 {
		t.Errorf("totals %d bytes, cargoSame snapshot %d bytes", len(full.Cargo), len(same))
	}
}

func TestCargoTooLargeOnTheWireIsDropped(t *testing.T) {
	h := newHarness(t)
	// Over the limit of the uncompressed wire body, so that the size on the wire
	// is asked for.
	long := func(n int) string { return strings.Repeat("<", n) }
	var rows []string
	for i := range 600 {
		rows = append(rows, fmt.Sprintf(`{"type_id":%d,"type_name":"%s","quantity":1,"unit":"%s"}`, i+1, long(64), long(16)))
	}
	h.game.set("list_cargo", `{"items":[`+strings.Join(rows, ",")+`]}`)
	h.site.wire = func(s site.Snapshot) int {
		if s.Cargo != nil {
			return site.MaxWire + 1
		}
		return 100
	}
	h.tick()
	if s := h.site.last(t); s.Cargo != nil || !s.CargoDropped || s.Industry == nil {
		t.Errorf("%+v", s)
	}
}

func TestCargoThatCompressesWellIsSent(t *testing.T) {
	h := newHarness(t)
	long := func(n int) string { return strings.Repeat("<", n) }
	var rows []string
	for i := range 600 {
		rows = append(rows, fmt.Sprintf(`{"type_id":%d,"type_name":"%s","quantity":1,"unit":"%s"}`, i+1, long(64), long(16)))
	}
	h.game.set("list_cargo", `{"items":[`+strings.Join(rows, ",")+`]}`)
	h.tick()
	if s := h.site.last(t); !h.sentFull(s) || len(s.Cargo) <= site.MaxWire {
		t.Errorf("%d bytes of cargo", len(s.Cargo))
	}
}

func TestRefusedCompressionIsNoted(t *testing.T) {
	h := newHarness(t)
	h.site.gzipRefused = true
	h.tick()
	h.wait()
	if n := strings.Count(h.log.String(), "uncompressed"); n != 1 {
		t.Errorf("%d notes: %s", n, h.log.String())
	}
}

// refuseCargo makes the site answer 400 to any snapshot with cargo, and counts
// those.
func (h *harness) refuseCargo() (refused *int) {
	h.loop.refineTaken, h.site.takesRefine = true, true // It is no older site.
	refused = new(int)
	h.site.refuse = func(s site.Snapshot) error {
		if s.Cargo == nil {
			return nil
		}
		*refused++
		return &site.APIError{Status: 400, Code: "bad_request"}
	}
	return refused
}

func TestRefusedCargoDoesNotBlockTheRest(t *testing.T) {
	h := newHarness(t)
	h.loop.push(site.Event{Kind: "job_ready", Data: map[string]any{}})
	refused := h.refuseCargo()
	h.tick()
	if h.site.count() != 0 || len(h.loop.queue) != 1 {
		t.Fatalf("%d posts, %d queued", h.site.count(), len(h.loop.queue))
	}
	start := h.clock.Now()
	h.wait()
	s := h.site.last(t)
	if s.Cargo != nil || s.CargoAt != nil || s.CargoSame || !s.CargoDropped || s.Industry == nil || !slices.Equal(eventKinds(s), []string{"job_ready"}) || len(h.loop.queue) != 0 {
		t.Errorf("%+v", s)
	}
	for h.clock.Now().Sub(start) < 10*time.Minute-15*second {
		h.wait()
		if s := h.site.last(t); !s.CargoDropped || s.Cargo != nil || s.CargoSame {
			t.Fatalf("at %v: %+v", h.clock.Now().Sub(start), s)
		}
	}
	if *refused != 1 {
		t.Errorf("cargo tried %d times in 10 minutes", *refused)
	}
	h.wait()
	if *refused != 2 {
		t.Errorf("cargo tried %d times after 10 minutes", *refused)
	}
	if n := strings.Count(h.log.String(), "refused the cargo"); n != 2 {
		t.Errorf("%d notes: %s", n, h.log.String())
	}
	// Taken at the next try, it is as usual again.
	h.site.refuse = nil
	for h.clock.Now().Sub(start) < 20*time.Minute+15*second {
		h.wait()
	}
	if s := h.site.last(t); !s.CargoSame || s.CargoDropped {
		t.Errorf("%+v", s)
	}
}

func TestRefusedCargoIsTriedAgainWhenItChanged(t *testing.T) {
	h := newHarness(t)
	refused := h.refuseCargo()
	h.tick()
	h.game.set("list_cargo", `{"items":[]}`)
	for range 4 {
		h.wait()
	}
	if *refused != 2 {
		t.Errorf("cargo tried %d times", *refused)
	}
}

func TestEventsRefusedWithoutCargoAreDropped(t *testing.T) {
	h := newHarness(t)
	h.loop.push(site.Event{Kind: "job_ready", Data: map[string]any{}})
	h.site.refuse = func(site.Snapshot) error { return &site.APIError{Status: 400, Code: "bad_request"} }
	h.tick()
	h.wait()
	if len(h.loop.queue) != 0 || h.site.count() != 0 {
		t.Errorf("%d queued", len(h.loop.queue))
	}
}

func TestCargoNotesAreNotRepeated(t *testing.T) {
	h := newHarness(t)
	read := func(cargo string) {
		h.game.set("list_cargo", cargo)
		h.clock.advance(time.Minute)
		h.tick()
	}
	count := func(text string) int { return strings.Count(h.log.String(), text) }
	bad := `{"items":[{"type_id":1,"quantity":1},{}]}`
	worse := `{"items":[{},{}]}`
	for _, c := range []struct {
		cargo          string
		one, two, gone int
	}{
		{bad, 1, 0, 0}, {bad, 1, 0, 0},
		{worse, 1, 1, 0}, {worse, 1, 1, 0},
		{`{}`, 1, 1, 1}, {`{}`, 1, 1, 1},
		// A reply that cannot be read says nothing about the rows.
		{worse, 1, 1, 1},
		{`{}`, 1, 1, 2},
		{`{"items":[]}`, 1, 1, 2},
		{worse, 1, 2, 2},
	} {
		read(c.cargo)
		if one, two, gone := count("skipped 1 rows"), count("skipped 2 rows"), count("no list of items"); one != c.one || two != c.two || gone != c.gone {
			t.Fatalf("%s: %d %d %d, want %d %d %d\n%s", c.cargo, one, two, gone, c.one, c.two, c.gone, h.log.String())
		}
	}
	types := hugeCargo()
	read(types)
	read(types)
	if count("more than 2000 types") != 1 {
		t.Error(h.log.String())
	}
}

func TestEventsWaitForTheSite(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", industry("running", "0"))
	h.tick()
	h.site.setDown(true)
	// Each new job id gives two events: 260 in all.
	for i := 1; i <= 130; i++ {
		h.game.set("list_industry", industry("running", fmt.Sprint(i)))
		h.wait()
	}
	if h.site.count() != 1 || h.loop.status.Site != "offline" || h.loop.status.LastError == "" || len(h.loop.queue) != 200 {
		t.Fatalf("%d posts, %+v, %d queued", h.site.count(), h.loop.status, len(h.loop.queue))
	}
	first := h.loop.queue[0].At
	h.site.setDown(false)
	var sent []site.Event
	for range 4 {
		h.wait()
		s := h.site.last(t)
		if len(s.Events) != 50 {
			t.Fatalf("%d events in a snapshot", len(s.Events))
		}
		sent = append(sent, s.Events...)
	}
	if sent[0].At != first || !slices.IsSortedFunc(sent, func(a, b site.Event) int { return int(a.At - b.At) }) || len(h.loop.queue) != 0 {
		t.Error("out of order")
	}
	if sent[0].Kind != "job_collected" || sent[1].Kind != "job_started" || h.loop.status.Site != "ok" || h.loop.status.LastError != "" {
		t.Errorf("%v %+v", sent[:2], h.loop.status)
	}
}

func TestPollIntervalOfTheSite(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		pollMs int
		want   time.Duration
	}{{45_000, 45 * second}, {1_000, 15 * second}, {600_000, 120 * second}, {0, 15 * second}} {
		h.site.pollMs = c.pollMs
		h.wait()
		if got := h.loop.nextTick.Sub(h.clock.Now()); got != c.want {
			t.Errorf("%d: %v", c.pollMs, got)
		}
	}
}

func TestAtMostOnePostInFiveSeconds(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.clock.advance(2 * second)
	h.tick()
	if h.site.count() != 1 || h.game.count("list_industry") != 1 || h.wait() != 3*second || h.site.count() != 2 {
		t.Errorf("%d posts", h.site.count())
	}
}

func TestRateLimitedPostWaitsAMinute(t *testing.T) {
	h := newHarness(t)
	h.site.fail = []error{&site.APIError{Status: 429}}
	h.tick()
	h.clock.advance(30 * second)
	h.tick()
	if len(h.site.attempts) != 1 || h.wait() != 30*second || h.site.count() != 1 {
		t.Errorf("%d attempts", len(h.site.attempts))
	}
}

func TestUnauthorizedIsRetriedOnce(t *testing.T) {
	h := newHarness(t)
	unauthorized := &site.APIError{Status: 401, Code: "invalid_token"}
	h.auth.next = "lgo_b"
	h.site.fail = []error{unauthorized}
	h.tick()
	if !slices.Equal(h.site.attempts, []string{"lgo_a", "lgo_b"}) || !slices.Equal(h.auth.invalidated, []string{"lgo_a"}) || h.site.count() != 1 {
		t.Errorf("%v %v", h.site.attempts, h.auth.invalidated)
	}
	if h.site.last(t).Cargo == nil {
		t.Error("the retried snapshot lost its cargo")
	}
	if h.next() {
		t.Error("the retried cargo is not acknowledged")
	}
	h.site.fail = []error{unauthorized, unauthorized}
	h.wait()
	if len(h.site.attempts) != 5 || h.loop.status.Site != "offline" {
		t.Errorf("%v", h.site.attempts)
	}
}

func TestBadRequestDropsTheEventsSent(t *testing.T) {
	h := newHarness(t)
	h.loop.push(site.Event{Kind: "job_ready", Data: map[string]any{}})
	refused := &site.APIError{Status: 400, Code: "bad_request"}
	h.site.fail = []error{refused, refused}
	h.tick()
	if len(h.loop.queue) != 1 {
		t.Error("an event is lost to what may be the cargo")
	}
	h.wait()
	if len(h.loop.queue) != 0 {
		t.Error("a refused event stays in the queue")
	}
}

func TestAuthErrorsStopTheLoop(t *testing.T) {
	for _, want := range []error{auth.ErrUnlinked, auth.ErrNoTokens, auth.ErrWrongSite} {
		h := newHarness(t)
		h.auth.err = want
		if err := h.loop.tick(context.Background()); !errors.Is(err, want) || len(h.site.attempts) != 0 {
			t.Errorf("%v: %v", want, err)
		}
	}
}

// The shapes are those of the game's published schema.
func TestGameStreamEvents(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", `{"modules":[
		{"module_id":"9223372036854775001","name":"Nursery","online":true,"job":{"job_id":"9223372036854775807","recipe":"Shell","recipe_id":1,"state":"running","runs":2}},
		{"module_id":7,"name":"Printer","online":true,"job":{"job_id":70,"recipe":"Lens","recipe_id":2,"state":"running","runs":9}}]}`)
	h.tick()
	ready := func(job, module string) {
		h.loop.gameEvent(gp.Event{Name: "industry_job_ready", Payload: json.RawMessage(`{"job_id":` + job + `,"module_id":` + module + `,"runs":9,"runs_made":4,"ended_early":true}`)})
	}
	ready(`"9223372036854775807"`, `"9223372036854775001"`)
	ready(`70`, `0`)                     // no module: found by the job
	ready(`70`, `"0"`)                   // the same, as a string
	ready(`71`, `7`)                     // another job than the module's: no recipe
	ready(`"9223372036854775806"`, `12`) // nothing known; equal to the first job as float64
	h.loop.gameEvent(gp.Event{Name: "server_shutdown", Payload: json.RawMessage(`{"at":1700000100,"seconds_left":60}`)})
	h.loop.gameEvent(gp.Event{Name: "server_shutdown", Payload: json.RawMessage(`{"at":0,"seconds_left":0}`)})
	h.clock.advance(5 * second)
	h.wait()
	events := h.site.last(t).Events
	want := []map[string]any{
		{"module": "Nursery", "recipe": "Shell", "recipeId": "1", "runs": 4.0},
		{"module": "Printer", "recipe": "Lens", "recipeId": "2", "runs": 4.0},
		{"module": "Printer", "recipe": "Lens", "recipeId": "2", "runs": 4.0},
		{"module": "Printer", "runs": 4.0},
		{"runs": 4.0},
		{"at": 1700000100.0, "seconds_left": 60.0},
		{"at": 0.0, "seconds_left": 0.0},
	}
	if len(events) != len(want) {
		t.Fatalf("%+v", events)
	}
	for i, data := range want {
		if !maps.Equal(events[i].Data, data) {
			t.Errorf("%d: %v, want %v", i, events[i].Data, data)
		}
	}
	if h.game.count("list_cargo") != 2 {
		t.Error("a ready job does not read the cargo again")
	}
}

func TestLinesOfUnknownShapeAreNotedOncePerMinute(t *testing.T) {
	h := newHarness(t)
	h.tick()
	notes := func() int { return strings.Count(h.log.String(), "unknown shape") }
	for range 50 {
		h.loop.gameEvent(gp.Event{})
	}
	if notes() != 1 || len(h.loop.queue) != 0 {
		t.Errorf("%d notes", notes())
	}
	h.clock.advance(time.Minute)
	h.loop.gameEvent(gp.Event{})
	if notes() != 2 || !strings.Contains(h.log.String(), "skipped 50 lines") {
		t.Errorf("%d notes: %s", notes(), h.log.String())
	}
}

func TestGameEventStreamIsRestartedWithBackoff(t *testing.T) {
	h := newHarness(t)
	h.tick()
	for _, backoff := range []time.Duration{second, 2 * second, 4 * second} {
		starts, _, ch := h.events.state()
		close(ch)
		<-drained(h.loop.gameEvents)
		h.loop.eventsEnded()
		if got := h.loop.eventsRetry.Sub(h.clock.Now()); got != backoff {
			t.Errorf("retry in %v, want %v", got, backoff)
		}
		h.wait()
		if after, _, _ := h.events.state(); after != starts+1 {
			t.Errorf("%d starts", after)
		}
	}
}

func drained(ch <-chan gp.Event) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	return done
}

func TestStatusFile(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.loop.writeStatus(false)
	got, err := ReadStatus(h.loop.StateDir)
	if err != nil || got.Site != "ok" || got.Game != "running" || got.Version != "1.0" || got.LastPostAt == nil || !got.At.Equal(h.clock.Now()) || got.Stopped {
		t.Fatalf("%+v %v", got, err)
	}
	h.clock.advance(4 * second)
	h.loop.writeStatus(false)
	if again, _ := ReadStatus(h.loop.StateDir); !again.At.Equal(got.At) {
		t.Error("written twice within 5 s")
	}
	h.clock.advance(second)
	h.loop.writeStatus(false)
	if again, _ := ReadStatus(h.loop.StateDir); again.At.Equal(got.At) {
		t.Error("not written after 5 s")
	}
}

// poll does what Run does on a "poll" of the site.
func (h *harness) poll() {
	h.t.Helper()
	h.loop.polled()
	if !h.clock.Now().Before(h.loop.nextTick) {
		h.tick()
	}
}

func TestRefusedReadsAreBoundedByTheCycleGap(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", `{"code":"game_error","data":{"detail":{"reason":"busy"}}}`)
	h.tick()
	for range 100 {
		h.poll()
	}
	if n := h.game.count("list_industry"); n != 1 {
		t.Errorf("%d list_industry calls", n)
	}
}

func TestFailingTokenIsBoundedByTheCycleGap(t *testing.T) {
	h := newHarness(t)
	h.auth.err = errors.New("cannot refresh")
	h.tick()
	for range 100 {
		h.poll()
	}
	if n := h.game.count("list_industry"); n != 1 {
		t.Errorf("%d list_industry calls", n)
	}
}

func TestRefusedShipDoesNotRepeatTheCargo(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", pipeError)
	h.tick()
	h.game.set("list_industry", industry("", ""))
	h.game.set("get_ship_state", `{"code":"game_error","data":{"detail":{"reason":"busy"}}}`)
	start := h.clock.Now().Add(30 * second)
	h.clock.advance(30 * second)
	h.tick()
	for h.loop.nextTick.Before(start.Add(2 * time.Minute)) {
		h.wait()
	}
	if n := h.game.count("list_cargo"); n > 3 || h.game.count("list_industry") < 8 {
		t.Errorf("%d list_cargo, %d list_industry", n, h.game.count("list_industry"))
	}
	if h.loop.backoff != 0 {
		t.Error("the pipe backoff outlives a successful reading")
	}
}

func TestClientsIsNotAskedWhileTheGameIsOpen(t *testing.T) {
	h := newHarness(t)
	h.tick()
	for range 7 {
		h.wait()
	}
	if n := h.game.count("list"); n != 1 {
		t.Errorf("%d `list` launches in two minutes", n)
	}
	// A game that stops answering is looked for again.
	h.game.set("list_industry", pipeError)
	h.wait()
	h.game.setClients(0)
	for range 3 {
		h.wait()
	}
	if h.site.last(t).Game != "closed" {
		t.Error("a closed game is not noticed")
	}
}

func TestTokenFailureKeepsTheEvents(t *testing.T) {
	h := newHarness(t)
	h.loop.push(site.Event{Kind: "job_ready", Data: map[string]any{}})
	// A refresh that the site refuses with 400 says nothing about the snapshot.
	h.auth.err = fmt.Errorf("refreshing the token: %w", &site.APIError{Status: 400, Code: "invalid_request"})
	h.tick()
	if len(h.loop.queue) != 1 || h.loop.status.Site != "offline" || len(h.site.attempts) != 0 {
		t.Errorf("%d queued, %+v", len(h.loop.queue), h.loop.status)
	}
}

func TestRefusedSnapshotIsLoggedOnce(t *testing.T) {
	h := newHarness(t)
	refused := &site.APIError{Status: 400, Code: "bad_request"}
	h.site.fail = []error{refused, refused, refused}
	for range 3 {
		h.loop.push(site.Event{Kind: "job_ready", Data: map[string]any{}})
		h.wait()
	}
	if n := strings.Count(h.log.String(), "dropped"); n != 1 || len(h.loop.queue) != 0 {
		t.Errorf("%d lines: %s", n, h.log.String())
	}
}

func TestStatusIsFreshAroundSlowCalls(t *testing.T) {
	h := newHarness(t)
	h.loop.writeStatus(true)
	var seen []time.Duration
	age := func() {
		s, err := ReadStatus(h.loop.StateDir)
		if err != nil {
			t.Error(err)
		}
		seen = append(seen, h.clock.Now().Sub(s.At))
	}
	h.game.onList, h.site.onPost = age, age
	h.clock.advance(40 * second)
	h.tick()
	if !slices.Equal(seen, []time.Duration{0, 0}) {
		t.Errorf("age of the status at `list` and at the post: %v", seen)
	}
}

func TestRefusedIndustryEndsThePipeBackoff(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.game.set("list_industry", pipeError)
	h.wait()
	h.game.set("list_industry", `{"code":"game_error","data":{"detail":{"reason":"busy"}}}`)
	h.until(31 * second)
	lists := h.game.count("list")
	h.until(time.Minute)
	if n := h.game.count("list"); n != lists || h.loop.backoff != 0 {
		t.Errorf("%d more `list` launches, backoff %v", n-lists, h.loop.backoff)
	}
	h.game.set("list_industry", pipeError)
	h.until(16 * second)
	if h.loop.backoff != 30*second {
		t.Errorf("the next backoff is %v", h.loop.backoff)
	}
}

func TestFailingClientsIsBackedOff(t *testing.T) {
	h := newHarness(t)
	h.game.listErr = errors.New("cannot list")
	h.tick()
	start := h.clock.Now()
	var at []time.Duration
	for n := 0; h.clock.Now().Sub(start) <= 330*second; h.clock.advance(second) {
		h.poll()
		if now := h.game.count("list"); now != n {
			n = now
			at = append(at, h.clock.Now().Sub(start))
		}
	}
	if !slices.Equal(at, []time.Duration{0, 30 * second, 90 * second, 210 * second, 330 * second}) || h.game.count("list_industry") != 0 {
		t.Errorf("`list` at %v", at)
	}
	if h.site.count() < 20 || !strings.Contains(h.loop.status.Game, "cannot list") {
		t.Errorf("%d posts, %q", h.site.count(), h.loop.status.Game)
	}
}

func TestPollFloodStaysInTheCallBudget(t *testing.T) {
	h := newHarness(t)
	for range 60 {
		h.poll()
		h.clock.advance(second)
	}
	industry, cargo, ship := h.game.count("list_industry"), h.game.count("list_cargo"), h.game.count("get_ship_state")
	// Cycles start every 5 s; the site's poll makes the cargo and the ship due
	// again after 15 s, so they are read at 0, 15, 30 and 45 s. Without that
	// there would be one read of each.
	if industry != 12 || cargo != 4 || ship != 4 {
		t.Errorf("in a minute: %d list_industry, %d list_cargo, %d get_ship_state", industry, cargo, ship)
	}
}

// endEvents ends the running stream as gp does, and lets the loop take it in.
func (h *harness) endEvents(end *gp.End) {
	h.t.Helper()
	_, _, ch := h.events.state()
	ch <- gp.Event{End: end}
	close(ch)
	for e := range h.loop.gameEvents {
		h.loop.gameEvent(e)
	}
	h.loop.eventsEnded()
	h.loop.writeStatus(true)
}

func (h *harness) status() Status {
	h.t.Helper()
	s, err := ReadStatus(h.loop.StateDir)
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func TestThreeFailedStartsPauseTheEvents(t *testing.T) {
	h := newHarness(t)
	h.tick()
	starts := func() int { n, _, _ := h.events.state(); return n }
	notes := func() int { return strings.Count(h.log.String(), "game events are unavailable") }
	failed := &gp.End{Failed: true, Kind: gp.Usage, ExitCode: 2, Message: "unknown event: server_shutdown", Lived: time.Second}
	run := func(d time.Duration) {
		for end := h.clock.Now().Add(d); h.clock.Now().Before(end); {
			h.clock.advance(5 * second)
			h.tick()
		}
	}
	// A failure counts once the next reading finds the game.
	fail := func() {
		h.endEvents(failed)
		h.clock.advance(5 * second)
		h.tick()
		h.loop.writeStatus(true)
	}
	for i := range 3 {
		fail()
		if i < 2 {
			run(15 * second)
		}
	}
	if starts() != 3 || notes() != 1 {
		t.Fatalf("%d starts, %d notes: %s", starts(), notes(), h.log.String())
	}
	s := h.status()
	if s.LastError != "game events are unavailable: unknown event: server_shutdown" ||
		s.Events == nil || s.Events.State != "unavailable" || s.Events.Message != failed.Message {
		t.Errorf("%+v %+v", s, s.Events)
	}
	posts := h.site.count()
	run(10*time.Minute - 5*second)
	if starts() != 3 || h.site.count() <= posts+20 || h.site.last(t).Industry == nil {
		t.Fatalf("%d starts, %d posts", starts(), h.site.count()-posts)
	}
	run(30 * second)
	if starts() != 4 {
		t.Fatalf("%d starts after the pause", starts())
	}
	// A further failure pauses again without another line.
	fail()
	run(5 * time.Minute)
	if starts() != 4 || notes() != 1 {
		t.Errorf("%d starts, %d notes", starts(), notes())
	}
	run(6 * time.Minute)
	_, _, ch := h.events.state()
	ch <- gp.Event{Started: true}
	h.loop.gameEvent(<-h.loop.gameEvents)
	h.loop.writeStatus(true)
	if s := h.status(); s.LastError != "" || s.Events == nil || s.Events.State != "ok" || s.Events.Message != "" {
		t.Errorf("%+v %+v", s, s.Events)
	}
}

func TestStreamedJobReachesTheSnapshot(t *testing.T) {
	for name, stamp := range map[string]time.Duration{"sane": -time.Hour, "far": -25 * time.Hour, "none": 0} {
		h := newHarness(t)
		h.game.set("list_industry", `{"modules":[{"module_id":2222222,"name":"Printer","online":true,"job":{"job_id":111111,"recipe":"Lens","recipe_id":1,"state":"running","runs":25}}]}`)
		h.tick()
		e := gp.Event{Name: "industry_job_ready", Payload: json.RawMessage(`{"ended_early":false,"job_id":111111,"module_id":2222222,"runs":25.0,"runs_made":25.0}`)}
		if stamp != 0 {
			e.Time = h.clock.Now().Add(stamp)
		}
		h.loop.gameEvent(e)
		h.clock.advance(5 * second)
		h.wait()
		events := h.site.last(t).Events
		want := h.clock.Now().Add(-5 * second)
		if name == "sane" {
			want = e.Time
		}
		if len(events) != 1 || events[0].Kind != "industry_job_ready" || events[0].At != want.UnixMilli() ||
			!maps.Equal(events[0].Data, map[string]any{"module": "Printer", "recipe": "Lens", "recipeId": "1", "runs": 25.0}) {
			t.Errorf("%s: %+v", name, events)
		}
		h.loop.writeStatus(true)
		if s := h.status(); s.Events == nil || s.Events.State != "ok" || s.Events.Last == nil || !s.Events.Last.Equal(want) {
			t.Errorf("%s: %+v", name, s.Events)
		}
	}
}

// quiet checks that nothing is held against the event stream.
func (h *harness) quiet(state string) {
	h.t.Helper()
	h.loop.writeStatus(true)
	s := h.status()
	if h.loop.eventsFails != 0 || s.LastError != "" || s.Events == nil || s.Events.State != state || s.Events.Message != "" {
		h.t.Errorf("fails=%d status=%+v events=%+v", h.loop.eventsFails, s, s.Events)
	}
	if strings.Contains(h.log.String(), "game events are unavailable") {
		h.t.Error(h.log.String())
	}
}

// again moves past the backoff and has the loop subscribe anew.
func (h *harness) again() {
	h.t.Helper()
	h.clock.advance(time.Minute)
	h.tick()
}

func TestNoClientAtTheEndIsNotAFailure(t *testing.T) {
	for _, kind := range []gp.ErrKind{gp.NoClient, gp.NoCharacter} {
		h := newHarness(t)
		h.tick()
		for _, lived := range []time.Duration{30 * time.Minute, second, second, second} {
			h.endEvents(&gp.End{Failed: true, Kind: kind, Message: "no game client", Lived: lived})
			h.quiet("waiting")
			h.again()
		}
	}
}

func TestStoppingTheStreamIsNotAFailure(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.loop.stopEvents()
	h.quiet("waiting")
}

func TestAnEndFollowedByAClosedGameIsNotAFailure(t *testing.T) {
	closes := map[string]func(h *harness){
		"no client":    func(h *harness) { h.game.set("list_industry", noClient) },
		"no character": func(h *harness) { h.game.set("list_industry", `{"code":"no_character"}`) },
	}
	for name, closeGame := range closes {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.tick()
			for range 4 {
				h.endEvents(&gp.End{Failed: true, Kind: gp.Pipe, Message: "the pipe broke", Lived: second})
				h.quiet("waiting")
				closeGame(h)
				h.again()
				h.quiet("waiting")
				h.game.set("list_industry", industry("", ""))
				h.again()
			}
			h.quiet("starting")
		})
	}
}

func TestAnEndWithTheGameStillThereIsAFailure(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.endEvents(&gp.End{Failed: true, Kind: gp.Pipe, Message: "the pipe broke", Lived: second})
	// A reading that fails decides nothing.
	h.game.set("list_industry", pipeError)
	h.again()
	h.quiet("waiting")
	h.game.set("list_industry", industry("", ""))
	h.again()
	h.loop.writeStatus(true)
	if s := h.status(); h.loop.eventsFails != 1 || s.Events == nil || s.Events.State != "unavailable" || s.Events.Message != "the pipe broke" {
		t.Errorf("fails=%d %+v", h.loop.eventsFails, s.Events)
	}
}

func TestFaultOfALivingStream(t *testing.T) {
	h := newHarness(t)
	h.tick()
	state := func(want string) {
		t.Helper()
		h.loop.writeStatus(true)
		if s := h.status(); s.Events == nil || s.Events.State != want {
			t.Errorf("want %s: %+v", want, s.Events)
		}
	}
	h.loop.gameEvent(gp.Event{Fault: &gp.End{Kind: gp.Pipe, Message: "the pipe broke"}})
	state("unavailable")
	h.loop.gameEvent(gp.Event{})
	state("unavailable")
	h.loop.gameEvent(gp.Event{Name: "server_shutdown", Payload: json.RawMessage(`{}`)})
	state("ok")
	h.loop.gameEvent(gp.Event{Fault: &gp.End{Kind: gp.NoClient, Message: "no game client"}})
	state("waiting")
	if h.loop.eventsFails != 0 {
		t.Errorf("%d", h.loop.eventsFails)
	}
}

// A module_id of 0 means none: the module is found by the job alone.
func TestModuleZeroFallsBackToTheJob(t *testing.T) {
	h := newHarness(t)
	h.game.set("list_industry", `{"modules":[
		{"module_id":0,"name":"Nobody","online":true},
		{"module_id":7,"name":"Printer","online":true,"job":{"job_id":111111,"recipe":"Lens","recipe_id":1,"state":"running","runs":25}}]}`)
	h.tick()
	got := h.loop.jobData([]byte(`{"job_id":111111,"module_id":0,"runs_made":25.0}`))
	if !maps.Equal(got, map[string]any{"module": "Printer", "recipe": "Lens", "recipeId": "1", "runs": 25.0}) {
		t.Errorf("%v", got)
	}
}

func TestThePauseOutlivesAClosedGame(t *testing.T) {
	h := newHarness(t)
	h.tick()
	starts := func() int { n, _, _ := h.events.state(); return n }
	for range eventsTries {
		h.endEvents(&gp.End{Failed: true, Kind: gp.Pipe, Message: "the pipe broke", Lived: second})
		h.again()
	}
	n := starts()
	check := func(game string) {
		t.Helper()
		h.loop.writeStatus(true)
		s := h.status()
		if s.Game != game || s.LastError != "game events are unavailable: the pipe broke" ||
			s.Events == nil || s.Events.State != "unavailable" || s.Events.Message != "the pipe broke" || starts() != n {
			t.Errorf("%d starts, %+v %+v", starts(), s, s.Events)
		}
	}
	check("running")
	h.game.set("list_industry", noClient)
	h.again()
	check("closed")
	h.game.set("list_industry", industry("", ""))
	h.again()
	check("running")
	h.clock.advance(eventsPause)
	h.tick()
	if starts() != n+1 {
		t.Errorf("%d starts after the pause", starts())
	}
}

// A tick may fall between the last item of a stream and the close of it.
func TestAPauseIsNotCutShortByTheBackoff(t *testing.T) {
	h := newHarness(t)
	h.tick()
	h.loop.eventsFails = eventsTries - 1
	_, _, ch := h.events.state()
	ch <- gp.Event{End: &gp.End{Failed: true, Kind: gp.Pipe, Message: "the pipe broke", Lived: second}}
	h.loop.gameEvent(<-h.loop.gameEvents)
	h.clock.advance(time.Minute)
	h.tick()
	want := h.clock.Now().Add(eventsPause)
	close(ch)
	<-drained(h.loop.gameEvents)
	h.loop.eventsEnded()
	if !h.loop.eventsRetry.Equal(want) {
		t.Errorf("retry in %v", h.loop.eventsRetry.Sub(h.clock.Now()))
	}
}
