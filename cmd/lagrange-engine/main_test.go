package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/lockfile"
)

const secret = "0123456789abcdef0123456789abcdef"

func envOf(m map[string]string) func(string) string {
	return func(name string) string { return m[name] }
}

func TestRefusesToStart(t *testing.T) {
	good := map[string]string{"API_BRIDGE_ENGINE_SECRET": secret, "ENGINE_STATE_DIR": t.TempDir(), "ENGINE_HEALTH_ADDR": "127.0.0.1:0"}
	for name, change := range map[string][2]string{
		"no secret":        {"API_BRIDGE_ENGINE_SECRET", ""},
		"short secret":     {"API_BRIDGE_ENGINE_SECRET", secret[1:]},
		"public api":       {"ENGINE_API_URL", "https://lagrange.social/api"},
		"open health port": {"ENGINE_HEALTH_ADDR", "0.0.0.0:8795"},
		"no accounts":      {"ENGINE_MAX_ACCOUNTS", "0"},
		"too many actions": {"ENGINE_ACTIONS_PER_TICK", "17"},
		"no state folder":  {"ENGINE_STATE_DIR", "/nonexistent/x"},
	} {
		env := map[string]string{}
		for k, v := range good {
			env[k] = v
		}
		env[change[0]] = change[1]
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out, errOut bytes.Buffer
		if code := run(ctx, []string{"run"}, envOf(env), &out, &errOut); code == 0 || errOut.Len() == 0 {
			t.Errorf("%s: started (%s)", name, errOut.String())
		}
		if strings.Contains(out.String()+errOut.String(), "123456789abcdef") {
			t.Errorf("%s: the secret is printed: %s", name, errOut.String())
		}
		cancel()
	}
}

func TestRunsUntilItIsStopped(t *testing.T) {
	asked := make(chan string, 16)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- r.URL.Path + " " + r.Header.Get("X-Engine-Secret"):
		default:
		}
		_, _ = w.Write([]byte(`{"accounts":[]}`))
	}))
	defer api.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := envOf(map[string]string{"API_BRIDGE_ENGINE_SECRET": secret, "ENGINE_API_URL": api.URL, "ENGINE_STATE_DIR": t.TempDir(), "ENGINE_HEALTH_ADDR": "127.0.0.1:18796"})
	var out, errOut bytes.Buffer
	code := make(chan int, 1)
	go func() { code <- run(ctx, []string{"run"}, env, &out, &errOut) }()
	if got := <-asked; got != "/bridge/engine/accounts "+secret {
		t.Error(got)
	}
	if err := healthcheck(ctx, env); err != nil {
		t.Error(err)
	}
	cancel()
	if got := <-code; got != 0 || strings.Contains(out.String(), secret) {
		t.Errorf("%d %s %s", got, out.String(), errOut.String())
	}
	if healthcheck(context.Background(), env) == nil {
		t.Error("healthy after the end")
	}
}

func TestOneEngineForOneState(t *testing.T) {
	dir := t.TempDir()
	unlock, ok, err := lockfile.TryLock(dir + "/engine.lock")
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := lock(ctx, dir); err == nil {
		t.Error("two engines with one state")
	}
	unlock()
	again, err := lock(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	again()
}
