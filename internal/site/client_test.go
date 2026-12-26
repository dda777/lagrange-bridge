package site

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dda777/lagrange-bridge/internal/version"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c, err := New(s.URL + "/api")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDoSendsJSONAndReadsReply(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/api/x" || string(body) != `{"a":"b"}` {
			t.Errorf("got %s %s %s", r.Method, r.URL.Path, body)
		}
		if got := r.Header.Get("User-Agent"); got != "lagrange-bridge/"+version.Version {
			t.Errorf("User-Agent %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization %q", got)
		}
		io.WriteString(w, `{"n":7}`)
	})
	var out struct{ N int }
	if err := c.Do(context.Background(), "POST", "/x", "tok", map[string]string{"a": "b"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.N != 7 {
		t.Fatalf("N = %d", out.N)
	}
}

func TestAPIError(t *testing.T) {
	for _, tc := range []struct {
		status    int
		body      string
		code      string
		retryable bool
	}{
		{400, `{"error":"invalid_grant","message":"m"}`, "invalid_grant", false},
		{429, `{"error":"rate_limited"}`, "rate_limited", true},
		{502, `<html>bad gateway</html>`, "", true},
		{403, ``, "", false},
	} {
		c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		})
		err := c.Do(context.Background(), "POST", "/x", "", nil, nil)
		var api *APIError
		if !errors.As(err, &api) || api.Status != tc.status || api.Code != tc.code {
			t.Errorf("status %d: %#v", tc.status, err)
		}
		if Retryable(err) != tc.retryable {
			t.Errorf("status %d: retryable %v", tc.status, !tc.retryable)
		}
	}
}

func TestNetworkErrorIsRetryable(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	c, err := New(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Do(context.Background(), "POST", "/x", "", nil, nil)
	if !errors.Is(err, ErrNetwork) || !Retryable(err) {
		t.Fatalf("%v", err)
	}
}

func TestBaseMustBeHTTPS(t *testing.T) {
	for base, ok := range map[string]bool{
		"":                              true,
		"https://lagrange.social/api":   true,
		"http://localhost:8787/api":     true,
		"http://127.0.0.1:8787":         true,
		"http://lagrange.social/api":    false,
		"http://localhost.example.com":  false,
		"http://127.0.0.1.example.com":  false,
		"http://localhost@example.com/": false,
		"ftp://lagrange.social":         false,
		"lagrange.social/api":           false,
	} {
		c, err := New(base)
		if (err == nil) != ok {
			t.Errorf("New(%q) error = %v", base, err)
		}
		if base == "" && c.Base != DefaultBase {
			t.Errorf("default base %q", c.Base)
		}
	}
}

func TestDoRefusesPlainHTTPBaseSetByHand(t *testing.T) {
	c := &Client{Base: "http://example.invalid/api"}
	err := c.Do(context.Background(), "POST", "/x", "tok", nil, nil)
	if err == nil || Retryable(err) {
		t.Fatalf("%v", err)
	}
}

func TestRedirectToAnotherHostIsRefused(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("request forwarded to another host")
	}))
	t.Cleanup(other.Close)
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	err := c.Do(context.Background(), "POST", "/x", "tok", map[string]string{"refresh_token": "r"}, nil)
	if !errors.Is(err, ErrRedirect) || Retryable(err) {
		t.Fatalf("%v", err)
	}
}

func TestSameHostRedirectIsFollowed(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/x" {
			http.Redirect(w, r, "/api/y", http.StatusTemporaryRedirect)
		}
	})
	if err := c.Do(context.Background(), "POST", "/x", "", nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestResponseIsCapped(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"s":"`+strings.Repeat("a", maxBody)+`"}`)
	})
	var out map[string]string
	if err := c.Do(context.Background(), "GET", "/x", "", nil, &out); err == nil {
		t.Fatal("oversized reply accepted")
	}
}

func TestIssuerIsNormalised(t *testing.T) {
	for base, want := range map[string]string{
		"":                                 DefaultBase,
		"HTTPS://Lagrange.Social:443/api/": DefaultBase,
		"http://localhost:80/api":          "http://localhost/api",
		"http://127.0.0.1:8787//":          "http://127.0.0.1:8787",
	} {
		c, err := New(base)
		if err != nil {
			t.Fatal(err)
		}
		if c.Issuer() != want || c.Base != want {
			t.Errorf("%q: issuer %q, base %q", base, c.Issuer(), c.Base)
		}
	}
	if got := (&Client{Base: DefaultBase + "/"}).Issuer(); got != DefaultBase {
		t.Errorf("hand-made client: %q", got)
	}
}

func TestFromEnv(t *testing.T) {
	var agent string
	s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { agent = r.UserAgent() }))
	t.Cleanup(s.Close)
	t.Setenv("LAGRANGE_API", s.URL)
	c, err := FromEnv("9.9")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Do(context.Background(), "GET", "/x", "", nil, nil); err != nil || agent != "lagrange-bridge/9.9" {
		t.Fatalf("%q %v", agent, err)
	}
	t.Setenv("LAGRANGE_API", "")
	if c, err := FromEnv("9.9"); err != nil || c.Base != DefaultBase {
		t.Fatalf("%v", err)
	}
	t.Setenv("LAGRANGE_API", "http://example.invalid")
	if _, err := FromEnv("9.9"); err == nil {
		t.Fatal("plain HTTP accepted")
	}
}

func TestMessagesAreShortAndSafe(t *testing.T) {
	for code, want := range map[string]string{
		"invalid_grant":         "the site answered 400 invalid_grant",
		"\x1b[2Jbad":            "the site answered 400",
		"Bad":                   "the site answered 400",
		strings.Repeat("a", 41): "the site answered 400",
	} {
		if got := (&APIError{Status: 400, Code: code}).Error(); got != want {
			t.Errorf("%q: %q", code, got)
		}
	}
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	c, err := New(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Do(context.Background(), "POST", "/x", "", nil, nil)
	var network *NetworkError
	if !errors.As(err, &network) {
		t.Fatalf("%v", err)
	}
	msg := network.Error()
	if !strings.HasPrefix(msg, "cannot reach "+strings.TrimPrefix(s.URL, "http://")+": ") || strings.Contains(msg, "Post ") || strings.Contains(msg, "dial tcp") {
		t.Errorf("%q", msg)
	}
}
