package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/journal"
	"github.com/dda777/lagrange-bridge/internal/lockfile"
)

// The test binary doubles as a fake ghostprotocol when CMD_GP is set.
func TestMain(m *testing.M) {
	if os.Getenv("CMD_GP") == "1" {
		fakeGP(os.Args[1:])
		return
	}
	// The locks of the games of the tests stay out of the real folder.
	dir, err := os.MkdirTemp("", "locks")
	if err != nil {
		panic(err)
	}
	gameLocks = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func fakeGP(args []string) {
	switch {
	case slices.Contains(args, "list"):
		fmt.Print(`[{"pid":1}]`)
	case slices.Contains(args, "call-json"):
		var request struct {
			Command   string
			Arguments map[string]json.RawMessage
		}
		json.NewDecoder(os.Stdin).Decode(&request)
		if reply, ok := fakeAction(request.Command, request.Arguments); ok {
			fmt.Print(reply)
			return
		}
		reply, _ := os.ReadFile("../../internal/gp/testdata/" + request.Command + ".json")
		// The game may name owners anywhere: none may get out, see the leak test.
		fmt.Print(strings.NewReplacer(`"item_id"`, `"owner_name":"Zz Owner","item_id"`, `"module_id"`, `"owner_name":"Zz Owner","module_id"`).Replace(string(reply)))
	case slices.Contains(args, "control"):
		fmt.Print(`{"draining":false,"required":false,"writer":null}`)
	case slices.Contains(args, "events"):
		time.Sleep(30 * time.Second)
	case slices.Contains(args, "pair"):
		fmt.Println(strings.Join(args, " "))
	}
}

// linked points the program at a fake site with the given stream and a linked
// store, and at the fake ghostprotocol. It returns the bodies posted.
func linked(t *testing.T, stream http.HandlerFunc) (posted chan []byte) {
	t.Helper()
	posted = make(chan []byte, 16)
	var once sync.Once
	first := make(chan struct{})
	store := environment(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bridge/state":
			posted <- unpacked(t, r)
			once.Do(func() { close(first) })
			io.WriteString(w, `{"ok":true,"pollMs":15000}`)
		case "/bridge/stream":
			w.(http.Flusher).Flush()
			select {
			case <-first:
				stream(w, r)
			case <-r.Context().Done():
			}
		default:
			w.WriteHeader(404)
		}
	})
	err := store.Save(auth.Tokens{Access: "lgo_a", Refresh: "lgor_a", IssuedAt: time.Now(), ExpiresIn: time.Hour, Issuer: os.Getenv("LAGRANGE_API"), Scope: []string{"bridge:read"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CMD_GP", "1")
	t.Setenv("LAGRANGE_GP", os.Args[0])
	return posted
}

func unpacked(t *testing.T, r *http.Request) []byte {
	var reader io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return nil
		}
		reader = z
	}
	body, _ := io.ReadAll(reader)
	return body
}

func say(event string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "event: hello\ndata: {}\n\nevent: %s\ndata: {}\n\n", event)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
}

func TestRunStopsWhenReplaced(t *testing.T) {
	posted := linked(t, say("replaced"))
	code, out, errOut := cli(t, "run")
	if code != 3 || !strings.Contains(errOut, "another lagrange-bridge") {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	var snapshot struct {
		Game     string
		Industry struct{ Modules []any }
	}
	body := <-posted
	if err := json.Unmarshal(body, &snapshot); err != nil || snapshot.Game != "running" || len(snapshot.Industry.Modules) != 11 {
		t.Errorf("%v %s", err, body)
	}
	if path := os.Getenv("SNAPSHOT_OUT"); path != "" {
		os.WriteFile(path, body, 0o600)
	}
	code, out, _ = cli(t, "status")
	if code != 0 || !strings.Contains(out, "bridge is not running") || !strings.Contains(out, "another lagrange-bridge") {
		t.Errorf("status after the end: %d %s", code, out)
	}
	code, out, _ = cli(t, "log")
	if code != 0 || !strings.Contains(out, `"command":"list_industry"`) || strings.Contains(out, "Cargo Bin") {
		t.Errorf("log: %d %s", code, out)
	}
	if code, out, _ = cli(t, "log", "-n", "1"); code != 0 || strings.Count(out, "\n") != 1 {
		t.Errorf("log -n 1: %d %q", code, out)
	}
}

func TestRunStopsWhenRevoked(t *testing.T) {
	linked(t, say("revoked"))
	code, _, errOut := cli(t, "run")
	if code != 2 || !strings.Contains(errOut, "lagrange-bridge link") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if _, err := auth.OpenStore(os.Getenv("LAGRANGE_BRIDGE_HOME")).Load(); err == nil {
		t.Error("tokens kept")
	}
}

func TestRunEndsCleanlyOnAnInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	linked(t, func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	var out, errOut strings.Builder
	start := time.Now()
	if code := run(ctx, []string{"run"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if time.Since(start) > 5*time.Second {
		t.Error("slow to stop")
	}
}

func TestRunNeedsALink(t *testing.T) {
	environment(t, approving)
	if code, _, errOut := cli(t, "run"); code != 2 || !strings.Contains(errOut, "lagrange-bridge link") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestOneRunAtATime(t *testing.T) {
	linked(t, say("replaced"))
	unlock, ok, err := lockfile.TryLock(os.Getenv("LAGRANGE_BRIDGE_HOME") + "/run.lock")
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	defer unlock()
	if code, _, errOut := cli(t, "run"); code != 1 || !strings.Contains(errOut, "already running") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestStatus(t *testing.T) {
	environment(t, approving)
	if code, out, _ := cli(t, "status"); code != 0 || out != "bridge is not running\n" {
		t.Errorf("%d %q", code, out)
	}
	file := os.Getenv("LAGRANGE_BRIDGE_HOME") + "/status.json"
	write := func(at time.Time) {
		data, _ := json.Marshal(map[string]any{"at": at, "site": "ok", "game": "running", "lastPostAt": at, "lastError": "", "version": "1.2"})
		os.WriteFile(file, data, 0o600)
	}
	write(time.Now())
	_, out, _ := cli(t, "status")
	for _, want := range []string{"site: ok", "game: running", "last sent: ", "version: 1.2"} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q: %s", want, out)
		}
	}
	last := time.Date(2026, 12, 27, 2, 31, 0, 0, time.Local)
	for want, events := range map[string]any{
		"events: not subscribed\n":        nil,
		"events: waiting for the game\n":  map[string]any{"state": "waiting"},
		"events: starting\n":              map[string]any{"state": "starting"},
		"events: ok, none yet\n":          map[string]any{"state": "ok"},
		"events: ok, last 02:31\n":        map[string]any{"state": "ok", "last": last},
		"events: unavailable: no  such\n": map[string]any{"state": "unavailable", "message": "no\x1b such"},
	} {
		data, _ := json.Marshal(map[string]any{"at": time.Now(), "site": "ok", "game": "running", "events": events})
		os.WriteFile(file, data, 0o600)
		if _, out, _ := cli(t, "status"); !strings.Contains(out, want) {
			t.Errorf("lacks %q: %q", want, out)
		}
	}
	write(time.Now().Add(-61 * time.Second))
	if _, out, _ = cli(t, "status"); !strings.HasPrefix(out, "bridge is not running") {
		t.Errorf("%q", out)
	}
}

func TestPair(t *testing.T) {
	environment(t, approving)
	t.Setenv("CMD_GP", "1")
	t.Setenv("LAGRANGE_GP", os.Args[0])
	for flags, scopes := range map[string]string{"--produce=false": "observe", "--produce": "observe,industry,cargo", "--loot": "observe,cargo", "--produce --loot": "observe,industry,cargo"} {
		code, out, errOut := cli(t, append([]string{"pair"}, strings.Fields(flags)...)...)
		if code != 0 || !strings.Contains(out, "--program Lagrange pair --scopes "+scopes+"\n") || !strings.Contains(out, "Allow") {
			t.Errorf("%d %q %q", code, out, errOut)
		}
	}
	if lines, err := journal.Tail(os.Getenv("LAGRANGE_BRIDGE_HOME"), 10); err != nil || len(lines) != 4 {
		t.Errorf("%q %v", lines, err)
	}
	if code, _, _ := cli(t, "pair", "observe,control"); code != 1 {
		t.Error("an argument was accepted")
	}
}

func TestRunIsRetriedWithoutTheKeyring(t *testing.T) {
	environment(t, approving)
	keyring.MockInitWithError(errors.New("no session bus yet"))
	t.Cleanup(keyring.MockInit)
	code, _, errOut := cli(t, "run")
	if code != 1 || !strings.Contains(errOut, "the system keyring is not available yet; retrying. If you have not linked this computer yet, run `lagrange-bridge link`") {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestStartupErrorReplacesTheStatus(t *testing.T) {
	environment(t, approving)
	file := os.Getenv("LAGRANGE_BRIDGE_HOME") + "/status.json"
	old, _ := json.Marshal(map[string]any{"at": time.Now(), "site": "ok", "game": "running"})
	os.WriteFile(file, old, 0o600)
	cli(t, "run")
	if _, out, _ := cli(t, "status"); !strings.Contains(out, "bridge is not running") || !strings.Contains(out, "not linked") {
		t.Errorf("%q", out)
	}
}

func TestControlCharactersAreNotPrinted(t *testing.T) {
	environment(t, approving)
	data, _ := json.Marshal(map[string]any{"at": time.Now(), "site": "ok", "game": "cannot read the game: \x1b[2Jboom\r\n\u202e", "lastError": "\x1b]0;x\x07", "version": "1"})
	os.WriteFile(os.Getenv("LAGRANGE_BRIDGE_HOME")+"/status.json", data, 0o600)
	_, out, _ := cli(t, "status")
	if strings.ContainsAny(out, "\x1b\r\x07\u202e") || !strings.Contains(out, "boom") {
		t.Errorf("%q", out)
	}
	if got := printable("a\x1b[31mb\nc\td"); got != "a [31mb c d" {
		t.Errorf("%q", got)
	}
}
