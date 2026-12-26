package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

type reply struct {
	status int
	body   string
}

const (
	pairBody    = `{"access_token":"lgo_new","refresh_token":"lgor_new","token_type":"Bearer","expires_in":3600,"scope":"bridge:read"}`
	startBody   = `{"device_code":"dev","user_code":"BCDF-GHJK","verification_uri":"{site}/oauth/link","verification_uri_complete":"{site}/oauth/link?code=BCDF-GHJK","expires_in":900,"interval":5}`
	pendingBody = `{"error":"authorization_pending","message":"authorization_pending"}`
)

var (
	ok      = reply{200, pairBody}
	pending = reply{400, pendingBody}
)

func failure(status int, code string) reply { return reply{status, `{"error":"` + code + `"}`} }

// fake is a site that answers token requests from a queue; the last reply
// repeats. A reply with status 0 drops the connection.
type fake struct {
	// mu orders the requests: the race detector does not see that a dropped
	// connection happens before the next one.
	mu      sync.Mutex
	t       *testing.T
	start   reply
	tokens  []reply
	device  []map[string]string
	asked   []map[string]string
	client  *site.Client
	handled func()
}

func newFake(t *testing.T, tokens ...reply) *fake {
	f := &fake{t: t, start: reply{200, startBody}, tokens: tokens}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	c, err := site.New(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.client = c
	return f
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]string
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		f.t.Error(err)
	}
	var next reply
	switch r.URL.Path {
	case "/oauth/device":
		f.device = append(f.device, body)
		next = f.start
	case "/oauth/token":
		f.asked = append(f.asked, body)
		if len(f.tokens) == 0 {
			f.t.Error("unexpected token request")
			next = failure(400, "unexpected")
			break
		}
		if f.handled != nil {
			f.handled()
		}
		next = f.tokens[0]
		if len(f.tokens) > 1 {
			f.tokens = f.tokens[1:]
		}
	default:
		f.t.Errorf("unexpected path %s", r.URL.Path)
	}
	if next.status == 0 {
		panic(http.ErrAbortHandler)
	}
	next.body = strings.ReplaceAll(next.body, "{site}", "http://"+r.Host)
	w.WriteHeader(next.status)
	io.WriteString(w, next.body)
}

type clock struct {
	t     time.Time
	waits []time.Duration
}

// fakeTime replaces the clock: sleeping only moves it forward.
func fakeTime(t *testing.T) *clock {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	oldNow, oldSleep := now, sleep
	now = func() time.Time { return c.t }
	sleep = func(ctx context.Context, d time.Duration) error {
		c.waits = append(c.waits, d)
		c.t = c.t.Add(d)
		return ctx.Err()
	}
	t.Cleanup(func() { now, sleep = oldNow, oldSleep })
	return c
}

func seconds(n ...int) []time.Duration {
	var d []time.Duration
	for _, s := range n {
		d = append(d, time.Duration(s)*time.Second)
	}
	return d
}

func link(f *fake) (Tokens, error) {
	return Link(context.Background(), f.client, "rig", []string{"bridge:read"}, func(string, string) {})
}

func TestLinkPollsUntilApproved(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, pending, pending, ok)
	var shown []string
	start := c.t
	got, err := Link(context.Background(), f.client, "rig", []string{"bridge:read", "other"}, func(code, uri string) {
		shown = append(shown, code, uri)
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Tokens{Access: "lgo_new", Refresh: "lgor_new", IssuedAt: start.Add(15 * time.Second), ExpiresIn: time.Hour, Issuer: f.client.Issuer(), Scope: []string{"bridge:read"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tokens %+v", got)
	}
	if !reflect.DeepEqual(shown, []string{"BCDF-GHJK", f.client.Base + "/oauth/link?code=BCDF-GHJK"}) {
		t.Errorf("shown %v", shown)
	}
	if !reflect.DeepEqual(c.waits, seconds(5, 5, 5)) {
		t.Errorf("waits %v", c.waits)
	}
	wantStart := map[string]string{"name": "rig", "platform": runtime.GOOS + "/" + runtime.GOARCH, "scope": "bridge:read other"}
	if !reflect.DeepEqual(f.device, []map[string]string{wantStart}) {
		t.Errorf("start request %v", f.device)
	}
	wantPoll := map[string]string{"grant_type": "urn:ietf:params:oauth:grant-type:device_code", "device_code": "dev"}
	if !reflect.DeepEqual(f.asked[0], wantPoll) {
		t.Errorf("poll request %v", f.asked[0])
	}
}

func TestLinkBacksOff(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, failure(400, "slow_down"), failure(429, "rate_limited"), pending, ok)
	if _, err := link(f); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.waits, seconds(5, 10, 15, 15)) {
		t.Errorf("waits %v", c.waits)
	}
}

func TestLinkBackOffIsCapped(t *testing.T) {
	c := fakeTime(t)
	var tokens []reply
	for range 14 {
		tokens = append(tokens, failure(429, "rate_limited"))
	}
	f := newFake(t, append(tokens, ok)...)
	if _, err := link(f); err != nil {
		t.Fatal(err)
	}
	if last := c.waits[len(c.waits)-1]; last != time.Minute {
		t.Errorf("last wait %v", last)
	}
}

func TestLinkSurvivesOutage(t *testing.T) {
	fakeTime(t)
	f := newFake(t, reply{}, failure(502, ""), ok)
	if _, err := link(f); err != nil {
		t.Fatal(err)
	}
}

func TestLinkStops(t *testing.T) {
	for _, tc := range []struct {
		reply reply
		want  error
		text  string
	}{
		{failure(400, "access_denied"), ErrDenied, "5 programs are already linked"},
		{failure(400, "expired_token"), ErrCodeExpired, "the code expired, run link again"},
		{failure(400, "invalid_request"), nil, "invalid_request"},
	} {
		fakeTime(t)
		f := newFake(t, tc.reply)
		got, err := link(f)
		if err == nil || !contains(err.Error(), tc.text) || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: %v", tc.text, err)
		}
		if got.Access != "" || len(f.asked) != 1 {
			t.Errorf("%s: tokens %+v after %d polls", tc.text, got, len(f.asked))
		}
	}
}

func TestLinkStopsWhenCodeLifetimeEnds(t *testing.T) {
	c := fakeTime(t)
	f := newFake(t, reply{})
	start := c.t
	_, err := link(f)
	if !errors.Is(err, ErrCodeExpired) {
		t.Fatalf("%v", err)
	}
	if elapsed := c.t.Sub(start); elapsed != 900*time.Second {
		t.Errorf("polled for %v", elapsed)
	}
}

func TestLinkStartFails(t *testing.T) {
	fakeTime(t)
	f := newFake(t)
	f.start = failure(400, "invalid_scope")
	_, err := link(f)
	var api *site.APIError
	if !errors.As(err, &api) || api.Code != "invalid_scope" {
		t.Fatalf("%v", err)
	}
}

func TestLinkHonoursContext(t *testing.T) {
	fakeTime(t)
	f := newFake(t, pending)
	ctx, cancel := context.WithCancel(context.Background())
	_, err := Link(ctx, f.client, "rig", []string{"bridge:read"}, func(string, string) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}

func TestLinkRefusesAStrangeReply(t *testing.T) {
	start := func(code, uri string) string {
		data, err := json.Marshal(map[string]any{"device_code": "dev", "user_code": code, "verification_uri_complete": uri, "expires_in": 900})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	good := "{site}/oauth/link"
	for _, body := range []string{
		start("bcdf-ghjk", good),
		start("BCDF-GHJK\x1b[2J", good),
		start("BCDF-GHJK\nX", good),
		start("BCDF-GHJK", "https://evil.example/oauth/link"),
		start("BCDF-GHJK", "http://127.0.0.1.evil.example/oauth/link"),
		start("BCDF-GHJK", "{site}@evil.example/oauth/link"),
		start("BCDF-GHJK", "ftp://127.0.0.1/oauth/link"),
		start("BCDF-GHJK", "{site}/oauth/link?a=\u202e"),
		start("BCDF-GHJK", "{site}/oauth/link?a=\x1b[2J"),
		start("BCDF-GHJK", ""),
	} {
		fakeTime(t)
		f := newFake(t)
		f.start = reply{200, body}
		shown := false
		_, err := Link(context.Background(), f.client, "rig", []string{"bridge:read"}, func(string, string) { shown = true })
		if err == nil || !contains(err.Error(), "unexpected reply from the site") || shown {
			t.Errorf("%q: shown %v, %v", body, shown, err)
		}
	}
}

func TestVerificationAddress(t *testing.T) {
	for uri, ok := range map[string]bool{
		"https://lagrange.social/oauth/link?code=BCDF-GHJK": true,
		"https://LAGRANGE.social/oauth/link":                true,
		"http://lagrange.social/oauth/link":                 false,
		"https://lagrange.social.evil.example/oauth/link":   false,
		"https://user@lagrange.social/oauth/link":           false,
	} {
		if got := trustedURI(uri, "https://lagrange.social/api"); got != ok {
			t.Errorf("%q: %v", uri, got)
		}
	}
}

func TestLinkTakesItsOwnSleep(t *testing.T) {
	f := newFake(t, ok)
	var waits []time.Duration
	_, err := Link(context.Background(), f.client, "rig", []string{"bridge:read"}, func(string, string) {}, WithSleep(func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}))
	if err != nil || !reflect.DeepEqual(waits, seconds(5)) {
		t.Fatalf("%v %v", waits, err)
	}
}
