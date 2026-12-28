package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

// pilotName stands for the name of the user in every path of this test.
const pilotName = "zzpilotnamezz"

// outgoing records every request the site gets.
type outgoing struct {
	mu       sync.Mutex
	requests map[string][]string // by path, a call id left out
}

func (o *outgoing) add(r *http.Request, body string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	path := r.URL.Path
	if strings.HasPrefix(path, "/bridge/calls/") {
		path = "/bridge/calls/result"
	}
	o.requests[path] = append(o.requests[path], fmt.Sprintf("%s %s %v %s", r.Method, r.URL, r.Header, body))
}

// Nothing that names a folder, the user or the computer goes to the site, however
// things fail here: a pilot shows his production, not his computer.
func TestNothingAboutThisComputerIsSent(t *testing.T) {
	sent := &outgoing{requests: map[string][]string{}}
	seen := map[string]bool{}
	var home string
	secrets := []string{pilotName}
	if u, err := user.Current(); err == nil {
		secrets = append(secrets, u.Username, u.HomeDir)
	}
	if name, err := os.Hostname(); err == nil {
		secrets = append(secrets, name)
	}
	secrets = append(secrets, os.TempDir())
	damaged := func(file string) func() {
		return func() { os.WriteFile(filepath.Join(home, file), []byte("{\n{}\n"), 0o600) }
	}
	local, server := []string{"--produce", "--engine", "local"}, []string{"--produce"}
	for name, c := range map[string]struct {
		args    []string
		prepare func()
		fault   string // what the fake game answers to an action
	}{
		"all is well":                {local, func() {}, ""},
		"engine.json damaged":        {local, damaged("engine.json"), ""},
		"engine.json not readable":   {local, func() { os.Mkdir(filepath.Join(home, "engine.json"), 0o700) }, ""},
		"a call":                     {server, func() {}, ""},
		"a call, calls.jsonl broken": {server, damaged("calls.jsonl"), ""},
		"a call, no pipe":            {server, func() {}, `{"code":"pipe_error","message":"open {home}"}`},
		"a call, an error":           {server, func() {}, `{"error":"open {home}"}`},
		"a call, no JSON":            {server, func() {}, `open {home}`},
		"a call, not paired":         {server, func() {}, `{"code":"not_paired","message":"no key in {home}","data":{"code":"not_paired","detail":{"path":"{home}"}}}`},
		"no ghostprotocol":           {server, func() { os.Setenv("LAGRANGE_GP", filepath.Join(home, "none")) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			mode := "server"
			if slices.Contains(c.args, "local") {
				mode = "local"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			posted := make(chan struct{}, 1)
			environment(t, func(w http.ResponseWriter, r *http.Request) {
				sent.add(r, string(unpacked(t, r)))
				switch {
				case r.URL.Path == "/oauth/device":
					approving(w, r)
				case r.URL.Path == "/oauth/token":
					// Good for so short a time that run asks for the next ones.
					io.WriteString(w, `{"access_token":"lgo_a","refresh_token":"lgor_a","token_type":"Bearer","expires_in":61,"scope":"bridge:read bridge:produce"}`)
				case r.URL.Path == "/bridge/state":
					fmt.Fprintf(w, `{"ok":true,"pollMs":15000,"cargoSpace":true,"cargoContainers":true,"cargoAccepts":true,"production":{"state":"running","mode":%q,"excluded":[],"resume":0,"goal":"17","holdStartsMs":0}}`, mode)
					select {
					case posted <- struct{}{}:
					default:
					}
				case r.URL.Path == "/bridge/plan":
					io.WriteString(w, `{"summary":"x","remaining":[],"printOrder":[],"goal":"17"}`)
					time.AfterFunc(100*time.Millisecond, cancel)
				case strings.HasPrefix(r.URL.Path, "/bridge/calls/"):
					io.WriteString(w, `{"ok":true}`)
					time.AfterFunc(100*time.Millisecond, cancel)
				case r.URL.Path == "/bridge/stream":
					w.(http.Flusher).Flush()
					select {
					case <-posted:
					case <-r.Context().Done():
						return
					}
					time.Sleep(200 * time.Millisecond) // The bridge takes the answer to its snapshot.
					now := time.Now().UnixMilli()
					fmt.Fprintf(w, "event: hello\ndata: {\"pollMs\":15000,\"serverTime\":%d}\n\n", now)
					if mode == "server" {
						fmt.Fprintf(w, "event: call\nid: AAAAAAAAAAAAAAAAAAAAAA\ndata: {\"id\":\"AAAAAAAAAAAAAAAAAAAAAA\",\"command\":\"collect_output\",\"arguments\":{\"module_id\":700000000002},\"sentAt\":%d,\"expiresAt\":%d}\n\n", now, now+30000)
					}
					quiet(w, r)
				case r.URL.Path == "/bridge/decisions":
					io.WriteString(w, `{"ok":true}`)
					if name != "all is well" { // There the plan comes later.
						time.AfterFunc(100*time.Millisecond, cancel)
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			})
			home = filepath.Join(os.Getenv("LAGRANGE_BRIDGE_HOME"), pilotName)
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"HOME", "USERPROFILE"} {
				t.Setenv(name, home)
			}
			for _, name := range []string{"USER", "USERNAME", "LOGNAME"} {
				t.Setenv(name, pilotName)
			}
			t.Setenv("LAGRANGE_BRIDGE_HOME", home)
			t.Setenv("CMD_GP", "1")
			t.Setenv("CMD_GP_JOB", filepath.Join(home, "job"))
			t.Setenv("CMD_GP_FAULT", strings.ReplaceAll(c.fault, "{home}", filepath.ToSlash(home)))
			t.Setenv("LAGRANGE_GP", os.Args[0])
			if code, _, errOut := cli(t, "link", "--produce"); code != 0 {
				t.Fatal(errOut)
			}
			if tokens, err := auth.OpenStore(home).Load(); err != nil || !slices.Contains(tokens.Scope, "bridge:produce") {
				t.Fatal(tokens.Scope, err)
			}
			c.prepare()
			clock = hasty{time.Now()}
			if mode == "server" {
				clock = wallclock.System{}
			}
			defer func() { clock = wallclock.System{} }()
			var out, errOut strings.Builder
			if code := run(ctx, append([]string{"run"}, c.args...), &out, &errOut); code != 0 {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
			if strings.HasPrefix(name, "engine.json") && !strings.Contains(out.String(), home) {
				t.Errorf("the pilot is not told which file it is: %s", out.String())
			}
			sent.mu.Lock()
			defer sent.mu.Unlock()
			for path, requests := range sent.requests {
				for _, request := range requests {
					for _, secret := range secrets {
						quoted, _ := json.Marshal(secret)
						if len(secret) > 3 && (strings.Contains(request, secret) || strings.Contains(request, strings.Trim(string(quoted), `"`))) {
							t.Errorf("%s tells %q: %.600s", path, secret, request)
						}
					}
					// A pilot names his containers, and the game may name an owner.
					for _, name := range []string{"Cargo Bin", "container_id", "Zz Owner"} {
						if strings.Contains(request, name) {
							t.Errorf("%s tells %q: %.600s", path, name, request)
						}
					}
					if path == "/bridge/plan" && !strings.Contains(request, `"item_id"`) {
						t.Errorf("the plan lacks the stacks: %.600s", request)
					}
				}
			}
			for path := range sent.requests {
				seen[path] = true
			}
			clear(sent.requests)
		})
	}
	for _, path := range []string{"/oauth/device", "/oauth/token", "/bridge/state", "/bridge/stream", "/bridge/decisions", "/bridge/plan", "/bridge/calls/result"} {
		if !seen[path] {
			t.Errorf("no request to %s was looked at", path)
		}
	}
}
