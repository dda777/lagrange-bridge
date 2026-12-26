package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/zalando/go-keyring"

	"github.com/dda777/lagrange-bridge/internal/auth"
)

func bridge(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// environment points the program at a fake site and an empty mocked keyring.
func environment(t *testing.T, h http.HandlerFunc) auth.Store {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	keyring.MockInit()
	linkOptions = []auth.LinkOption{auth.WithSleep(func(ctx context.Context, _ time.Duration) error { return ctx.Err() })}
	t.Cleanup(func() { linkOptions = nil })
	dir := t.TempDir()
	t.Setenv("LAGRANGE_API", s.URL)
	t.Setenv("LAGRANGE_BRIDGE_HOME", dir)
	return auth.OpenStore(dir)
}

func approving(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/bridge/oauth/device" {
		io.WriteString(w, `{"device_code":"secret-device","user_code":"BCDF-GHJK","verification_uri":"http://`+r.Host+`/link","verification_uri_complete":"http://`+r.Host+`/link?code=BCDF-GHJK","expires_in":900,"interval":1}`)
		return
	}
	io.WriteString(w, `{"access_token":"lgb_secret","refresh_token":"lgbr_secret","token_type":"Bearer","expires_in":3600,"scope":"bridge:read"}`)
}

func TestLink(t *testing.T) {
	store := environment(t, approving)
	code, out, errOut := bridge(t, "link", "--name", "rig")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"BCDF-GHJK", "/link?code=BCDF-GHJK", "linked"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q: %s", want, out)
		}
	}
	if strings.Contains(out+errOut, "secret") {
		t.Errorf("secret printed: %s%s", out, errOut)
	}
	if got, err := store.Load(); err != nil || got.Refresh != "lgbr_secret" {
		t.Fatalf("stored: %v", err)
	}

	code, _, errOut = bridge(t, "link")
	if code != 1 || !strings.Contains(errOut, "--force") {
		t.Errorf("second link: %d %s", code, errOut)
	}
	if code, _, errOut = bridge(t, "link", "--force"); code != 0 {
		t.Errorf("forced link: %d %s", code, errOut)
	}
}

func TestLinkProduceNotOffered(t *testing.T) {
	var scope string
	store := environment(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		scope = string(body)
		w.WriteHeader(400)
		io.WriteString(w, `{"error":"invalid_scope","message":"invalid_scope"}`)
	})
	code, _, errOut := bridge(t, "link", "--produce")
	if code != 1 || !strings.Contains(errOut, "does not offer production yet") {
		t.Errorf("%d %s", code, errOut)
	}
	if !strings.Contains(scope, `"scope":"bridge:read bridge:produce"`) {
		t.Errorf("request %s", scope)
	}
	if _, err := store.Load(); err == nil {
		t.Error("tokens stored")
	}
}

func TestLinkRefusesPlainHTTP(t *testing.T) {
	environment(t, approving)
	t.Setenv("LAGRANGE_API", "http://example.invalid/api")
	if code, _, errOut := bridge(t, "link"); code != 1 || !strings.Contains(errOut, "HTTPS") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestVersionAndUsage(t *testing.T) {
	if code, out, _ := bridge(t, "version"); code != 0 || out != "dev\n" {
		t.Errorf("version: %d %q", code, out)
	}
	for _, args := range [][]string{nil, {"nope"}, {"link", "--bad"}, {"link", "extra"}} {
		if code, _, errOut := bridge(t, args...); code != 1 || errOut == "" {
			t.Errorf("%v: %d %q", args, code, errOut)
		}
	}
}

func TestDeviceName(t *testing.T) {
	for in, want := range map[string]string{
		"rig":                            "rig",
		" a\x00b\nc\u202ed ":             "abcd",
		"\x01\x02":                       "bridge",
		"":                               "bridge",
		strings.Repeat("я", 50):          strings.Repeat("я", 40),
		strings.Repeat("\U0001F680", 30): strings.Repeat("\U0001F680", 20),
		strings.Repeat("a", 39) + " b":   strings.Repeat("a", 39),
	} {
		got := deviceName(in)
		if got != want {
			t.Errorf("deviceName(%q) = %q", in, got)
		}
		if n := len(utf16.Encode([]rune(got))); n > 40 {
			t.Errorf("%q is %d units", got, n)
		}
	}
}

func TestInterrupted(t *testing.T) {
	environment(t, approving)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errOut strings.Builder
	if code := run(ctx, []string{"link"}, &out, &errOut); code != 1 || errOut.String() != "interrupted\n" {
		t.Errorf("%d %q", code, errOut.String())
	}
}

func TestUnreachableSite(t *testing.T) {
	environment(t, approving)
	s := httptest.NewServer(http.NotFoundHandler())
	s.Close()
	t.Setenv("LAGRANGE_API", s.URL)
	code, _, errOut := bridge(t, "link")
	if code != 1 || !strings.HasPrefix(errOut, "error: cannot reach 127.0.0.1:") || strings.Contains(errOut, "Post ") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestLinkSavesTheTokensWithoutTheLock(t *testing.T) {
	store := environment(t, approving)
	// A directory in place of the lock file makes locking fail.
	if err := os.Mkdir(filepath.Join(os.Getenv("LAGRANGE_BRIDGE_HOME"), "refresh.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := bridge(t, "link")
	if code != 0 || strings.Count(errOut, "warning:") != 1 {
		t.Fatalf("exit %d: %q", code, errOut)
	}
	if got, err := store.Load(); err != nil || got.Refresh != "lgbr_secret" {
		t.Fatalf("stored: %v", err)
	}
}
