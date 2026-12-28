//go:build linux

package fleet

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

// The program with 1000 accounts against a fake api, each with two modules, short
// jobs and a cargo of 100 KB. It takes two minutes:
//
//	ENGINE_LOAD=1 go test ./internal/fleet -run TestLoad -v
func TestLoad(t *testing.T) {
	if os.Getenv("ENGINE_LOAD") == "" {
		t.Skip("ENGINE_LOAD is not set")
	}
	const accounts, health = 1000, "127.0.0.1:18795"
	bin := filepath.Join(t.TempDir(), "lagrange-engine")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/lagrange-engine").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	api := newFakeAPI(t, wallclock.System{})
	api.padding = strings.Repeat("x", 100_000)
	for i := range accounts {
		api.pilot(fmt.Sprintf("acc_%d", i), map[string]int{"7": 1000, "8": 1000}, "1", "2")
	}
	cmd := exec.Command(bin, "run")
	cmd.Env = []string{"API_BRIDGE_ENGINE_SECRET=" + testSecret, "ENGINE_API_URL=" + api.URL, "ENGINE_STATE_DIR=" + t.TempDir(), "ENGINE_HEALTH_ADDR=" + health, "GOMEMLIMIT=" + os.Getenv("LOAD_GOMEMLIMIT")}
	if os.Getenv("LOAD_GOMEMLIMIT") == "" {
		cmd.Env[4] = "GOMEMLIMIT=48MiB"
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	look := func() (h Health) {
		res, err := http.Get("http://" + health)
		if err == nil {
			_ = json.NewDecoder(res.Body).Decode(&h)
			res.Body.Close()
		}
		return h
	}
	memory := func(name string) int {
		data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", cmd.Process.Pid))
		kb, _ := strconv.Atoi(regexp.MustCompile(name + `:\s+(\d+)`).FindStringSubmatch(string(data))[1])
		return kb / 1024
	}
	time.Sleep(60 * time.Second) // All have their first plan by then.
	first, began := look(), time.Now()
	rest := first.Goroutines
	for time.Since(began) < 60*time.Second {
		time.Sleep(50 * time.Millisecond)
		if n := look().Goroutines; n > 0 {
			rest = min(rest, n)
		}
	}
	last, passed := look(), time.Since(began).Seconds()
	starts := 0
	api.with(func() {
		for _, p := range api.pilots {
			starts += p.starts
		}
	})
	t.Logf("%d accounts: %.0f ticks/s, RSS %d MiB (peak %d MiB), %d goroutines at the quietest, %d now, %d starts, %d plans",
		last.Accounts, float64(last.Ticks-first.Ticks)/passed, memory("VmRSS"), memory("VmHWM"), rest, last.Goroutines, starts, api.planned)
	stopped := time.Now()
	_ = cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
	state := cmd.ProcessState
	t.Logf("stopped in %v, CPU %v user %v system", time.Since(stopped).Round(time.Millisecond), state.UserTime().Round(time.Millisecond), state.SystemTime().Round(time.Millisecond))
	if last.Accounts != accounts {
		t.Errorf("%+v", last)
	}
}

// How many ticks a second one process can do: the same accounts with a clock so
// fast that they never rest. The fake api shares the computer.
func TestLoadCeiling(t *testing.T) {
	if os.Getenv("ENGINE_LOAD") == "" {
		t.Skip("ENGINE_LOAD is not set")
	}
	r := newRig(t)
	r.clock.speed = 100
	for i := range 1000 {
		r.api.pilot(fmt.Sprintf("acc_%d", i), map[string]int{"7": 1}, "1", "2")
	}
	f := r.start(t.TempDir())
	time.Sleep(10 * time.Second)
	before := f.ticks.Load()
	time.Sleep(10 * time.Second)
	t.Logf("%.0f ticks/s", float64(f.ticks.Load()-before)/10)
}
