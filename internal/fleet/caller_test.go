package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/wallclock/clocktest"
)

// startArgs is a start_job the allow list takes.
func startArgs() map[string]json.RawMessage {
	return map[string]json.RawMessage{"module_id": json.RawMessage(`1`), "recipe_id": json.RawMessage(`7`), "runs": json.RawMessage(`2`)}
}

func serverFor(t *testing.T, h http.HandlerFunc) (*remoteCaller, *clocktest.Clock) {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	client, err := NewClient(s.URL, testSecret)
	if err != nil {
		t.Fatal(err)
	}
	clock := clocktest.New()
	return &remoteCaller{client: client, account: "a", clock: clock, stopping: context.Background(), halted: func() {}}, clock
}

// Every reply the api can give to a call. Certain is what must be certain before
// the engine may start the same work again: that the game has not got the call.
func TestOutcomeOfEveryReply(t *testing.T) {
	const later = 80 * time.Second
	base := clocktest.New().Now()
	at := json.Number(json.Number(itoa(base.Add(later).UnixMilli())))
	for name, c := range map[string]struct {
		status int
		body   string
		want   error  // nil: the game answered
		reason string // of the game's answer
		hold   time.Duration
		halted bool
	}{
		"ok":                          {200, `{"id":"x","kind":"ok","reason":null,"reply":{"job_id":1}}`, nil, "", 0, false},
		"game":                        {200, `{"id":"x","kind":"game","reason":"busy","reply":{"code":"game_error","data":{"code":"game_error","detail":{"reason":"busy"}}}}`, nil, "busy", 0, false},
		"game, scope_denied":          {200, `{"id":"x","kind":"game","reason":"scope_denied","reply":{"code":"scope_denied"}}`, nil, "scope_denied", 0, false},
		"game, reply cut":             {200, `{"id":"x","kind":"game","reason":"reply too large","reply":{}}`, nil, "refused", 0, false},
		"game, reply cut, reason":     {200, `{"id":"x","kind":"game","reason":"busy","reply":{}}`, nil, "busy", 0, false},
		"pipe":                        {200, `{"id":"x","kind":"pipe","reason":"x","reply":{},"settleAt":` + at.String() + `}`, gp.ErrOutcomeUnknown, "", later, false},
		"pipe without settleAt":       {200, `{"id":"x","kind":"pipe","reason":"x","reply":{}}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"expired at the bridge":       {200, `{"id":"x","kind":"expired","reason":"x","reply":{}}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"not_allowed by the bridge":   {200, `{"id":"x","kind":"not_allowed","reason":"x","reply":{}}`, gp.ErrNotStarted, "", 1, false},
		"not_sent":                    {200, `{"id":"x","kind":"not_sent","reason":"x","reply":{}}`, gp.ErrNotStarted, "", 1, false},
		"a new kind":                  {200, `{"id":"x","kind":"tachyon","reason":"x","reply":{}}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"no JSON":                     {200, `<html>`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"cut JSON":                    {200, `{"kind":"ok","reply":{"job`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"too large":                   {200, `{"kind":"ok","reply":{"x":"` + strings.Repeat("x", maxReply) + `"}}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"504 outcome_unknown":         {504, `{"error":"outcome_unknown","message":"x","id":"x","sentAt":1,"expiresAt":2,"settleAt":` + at.String() + `}`, gp.ErrOutcomeUnknown, "", later, false},
		"504 of something in between": {504, `Gateway Timeout`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"409 hold":                    {409, `{"error":"hold","message":"x","until":` + at.String() + `}`, gp.ErrNotStarted, "", later, false},
		"409 bridge_offline":          {409, `{"error":"bridge_offline"}`, gp.ErrNotStarted, "", 1, false},
		"409 revoked":                 {409, `{"error":"revoked"}`, gp.ErrNotStarted, "", 1, false},
		"409 aborted":                 {409, `{"error":"aborted"}`, gp.ErrNotStarted, "", 1, false},
		"409 expired":                 {409, `{"error":"expired"}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"409 with a new code":         {409, `{"error":"tachyon"}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"403 not_running":             {403, `{"error":"not_running"}`, gp.ErrNotStarted, "", 1, true},
		"403 insufficient_scope":      {403, `{"error":"insufficient_scope"}`, gp.ErrNotStarted, "", 1, false},
		"400 not_allowed":             {400, `{"error":"not_allowed"}`, gp.ErrNotStarted, "", 1, false},
		"400 bad_request":             {400, `{"error":"bad_request"}`, gp.ErrNotStarted, "", 1, false},
		"404 not_found":               {404, `{"error":"not_found"}`, gp.ErrNotStarted, "", 1, false},
		"404 without a code":          {404, `no`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"429 busy":                    {429, `{"error":"busy"}`, gp.ErrNotStarted, "", 1, false},
		"a known code, other status":  {500, `{"error":"hold"}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"500":                         {500, `{"error":"internal"}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"502":                         {502, ``, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"503":                         {503, `{"error":"busy"}`, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
		"a redirect":                  {307, ``, gp.ErrOutcomeUnknown, "", 110 * time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			requests, halted := 0, false
			r, clock := serverFor(t, func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			})
			r.halted = func() { halted = true }
			reply, err := r.Call(context.Background(), "start_job", startArgs())
			if !errors.Is(err, c.want) || err != nil && errors.Is(err, gp.ErrNotStarted) == errors.Is(err, gp.ErrOutcomeUnknown) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			if c.want == nil && gp.Reason(reply) != c.reason {
				t.Errorf("reason %q in %s", gp.Reason(reply), reply.Raw)
			}
			if requests != 1 {
				t.Errorf("%d requests", requests)
			}
			if halted != c.halted {
				t.Errorf("halted %v", halted)
			}
			held := r.holdUntil.Sub(clock.Now())
			switch {
			case c.hold == 0 && !r.holdUntil.IsZero(), c.hold > 1 && held != c.hold:
				t.Errorf("held for %v, want %v", held, c.hold)
			case c.hold == 1 && (held < refusedFirst*2/3-1 || held > refusedFirst): // The pause after a refusal.
				t.Errorf("held for %v", held)
			}
		})
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// Connections that end: only one that never came about proves that nothing was
// sent. And a POST is never sent a second time.
func TestBrokenConnections(t *testing.T) {
	var requests atomic.Int64
	r, _ := serverFor(t, func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
		panic(http.ErrAbortHandler)
	})
	for i := range 3 {
		if _, err := r.Call(context.Background(), "collect_output", map[string]json.RawMessage{"module_id": json.RawMessage(`1`)}); !errors.Is(err, gp.ErrOutcomeUnknown) {
			t.Error(err)
		}
		if n := int(requests.Load()); n != i+1 {
			t.Fatalf("%d requests after %d calls", n, i+1)
		}
	}
	// Nobody listens.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "http://" + l.Addr().String()
	l.Close()
	if r.client, err = NewClient(address, testSecret); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Call(context.Background(), "start_job", startArgs()); !errors.Is(err, gp.ErrNotStarted) {
		t.Error(err)
	}
}

func TestACallThatTakesTooLongIsUnknown(t *testing.T) {
	release := make(chan struct{})
	r, _ := serverFor(t, func(http.ResponseWriter, *http.Request) { <-release })
	defer close(release)
	r.client.CallTimeout = 50 * time.Millisecond
	if _, err := r.Call(context.Background(), "start_job", startArgs()); !errors.Is(err, gp.ErrOutcomeUnknown) {
		t.Error(err)
	}
}

// The hold of a lost action must cover the time in which the api may still have
// it executed, and the wait for an answer the time in which it may give one.
func TestTimesFitTogether(t *testing.T) {
	if slowest := queueTTL + executeWithin + resultGrace; callTimeout <= slowest || unconfirmedFor != slowest+settleMargin {
		t.Errorf("%v %v", callTimeout, unconfirmedFor)
	}
	if c := (&Fleet{}).engineConfig(nil); c.HoldFor != unconfirmedFor || c.MaxChecksPerTick < 1 {
		t.Errorf("%+v", c)
	}
}

func TestRefusedActionsBackOff(t *testing.T) {
	r, clock := serverFor(t, func(w http.ResponseWriter, _ *http.Request) { fail(w, 409, "bridge_offline") })
	last := time.Duration(0)
	for i := range 8 {
		clock.Advance(time.Hour)
		_, _ = r.Call(context.Background(), "start_job", startArgs())
		held := r.holdUntil.Sub(clock.Now())
		if most := min(refusedMax, refusedFirst<<i); held > most || held < most*2/3-1 {
			t.Errorf("refusal %d: held for %v", i, held)
		}
		last = held
	}
	// A reading holds nothing, and it says that the tick has failed.
	r.begin()
	until := r.holdUntil
	if _, err := r.Call(context.Background(), "list_industry", nil); err == nil || !r.failed || !r.holdUntil.Equal(until) {
		t.Error(err, r.failed, last)
	}
}

func TestAClockAheadDoesNotHoldForever(t *testing.T) {
	r, clock := serverFor(t, func(w http.ResponseWriter, _ *http.Request) {
		fail(w, 409, "hold", "until", time.Now().Add(100*365*24*time.Hour).UnixMilli())
	})
	_, _ = r.Call(context.Background(), "start_job", startArgs())
	if held := r.holdUntil.Sub(clock.Now()); held != maxHold {
		t.Error(held)
	}
}

// Once the engine stops, readings end at once and nothing new begins, but an
// action that was sent is waited for.
func TestStoppingSparesTheActionInFlight(t *testing.T) {
	arrived, release := make(chan string, 4), make(chan struct{})
	r, _ := serverFor(t, func(w http.ResponseWriter, req *http.Request) {
		data, _ := io.ReadAll(req.Body)
		arrived <- string(data)
		select {
		case <-release:
			answer(w, 200, map[string]any{"kind": "ok", "reply": map[string]any{"job_id": 1}})
		case <-req.Context().Done():
		}
	})
	stopping, stop := context.WithCancel(context.Background())
	r.stopping = stopping
	result := make(chan error, 1)
	go func() { _, err := r.Call(context.Background(), "start_job", startArgs()); result <- err }()
	<-arrived
	stop()
	select {
	case err := <-result:
		t.Fatal("the action was given up:", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-result; err != nil {
		t.Error(err)
	}
	if _, err := r.Call(context.Background(), "start_job", startArgs()); !errors.Is(err, gp.ErrNotStarted) || len(arrived) != 0 {
		t.Error("a call began after the stop:", err)
	}
}

func TestNewClientRefuses(t *testing.T) {
	for name, c := range map[string][2]string{
		"no secret":        {"http://api:8788", ""},
		"short secret":     {"http://api:8788", testSecret[1:]},
		"secret with a CR": {"http://api:8788", testSecret + "\r\n"},
		"public site":      {"https://lagrange.social/api", testSecret},
		"public over HTTP": {"http://lagrange.social/api", testSecret},
		"public address":   {"http://8.8.8.8", testSecret},
		"user info":        {"http://a:b@api:8788", testSecret},
		"nothing":          {"", testSecret},
	} {
		if _, err := NewClient(c[0], c[1]); err == nil || strings.Contains(err.Error(), "0123456789") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, base := range []string{"http://api:8788", "http://127.0.0.1:1/", "http://172.28.0.11:8788"} {
		if _, err := NewClient(base, testSecret); err != nil {
			t.Error(base, err)
		}
	}
}

// A proxy from the environment would learn the secret, and the api refuses what
// comes through one.
func TestNoProxyIsUsed(t *testing.T) {
	c, err := NewClient("http://api:8788", testSecret)
	if err != nil || c.http.Transport.(*http.Transport).Proxy != nil {
		t.Error("the environment may name a proxy", err)
	}
}

// The api closes a connection after 5 s without a request. A call written into it
// at that moment would have no outcome.
func TestIdleConnectionsAreDroppedBeforeTheAPIDoes(t *testing.T) {
	c, err := NewClient("http://api:8788", testSecret)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.http.Transport.(*http.Transport).IdleConnTimeout; got <= 0 || got > 4*time.Second {
		t.Error(got)
	}
}
