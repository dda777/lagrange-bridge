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
