// Command lagrange-engine runs the production of the pilots who chose the
// engine on lagrange.social. It runs next to the api, in the same private
// network, and has the pilots' bridges execute its calls.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/fleet"
	"github.com/dda777/lagrange-bridge/internal/lockfile"
	"github.com/dda777/lagrange-bridge/internal/version"
	"github.com/dda777/lagrange-bridge/internal/wallclock"
)

const usage = `usage:
  lagrange-engine run
  lagrange-engine healthcheck
  lagrange-engine version

environment:
  API_BRIDGE_ENGINE_SECRET  the secret the api expects, required
  ENGINE_API_URL            the api inside the private network (http://api:8788)
  ENGINE_STATE_DIR          where the state of the accounts is kept (/state)
  ENGINE_HEALTH_ADDR        loopback address of the health check (127.0.0.1:8795)
  ENGINE_MAX_ACCOUNTS       how many accounts to run at most (1000)
  ENGINE_ACTIONS_PER_TICK   actions after one reading: 0 for two in each module,
                            1 for one every 15 s (0)
`

// lockWait is how long another engine with the same state may take to end.
const lockWait = 40 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, env func(string) string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprint(stderr, usage)
		return 1
	}
	var err error
	switch args[0] {
	case "run":
		err = serve(ctx, env, stdout)
	case "healthcheck":
		err = healthcheck(ctx, env)
	case "version":
		fmt.Fprintln(stdout, version.Version)
	default:
		fmt.Fprint(stderr, usage)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

type settings struct {
	client      *fleet.Client
	state       string
	health      string
	maxAccounts int
	perTick     int
}

func or(value, otherwise string) string {
	if value == "" {
		return otherwise
	}
	return value
}

func healthAddr(env func(string) string) (string, error) {
	addr := or(env("ENGINE_HEALTH_ADDR"), "127.0.0.1:8795")
	host, _, err := net.SplitHostPort(addr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return "", errors.New("ENGINE_HEALTH_ADDR must be a loopback address with a port")
	}
	return addr, nil
}

func readSettings(env func(string) string) (s settings, err error) {
	if s.client, err = fleet.NewClient(or(env("ENGINE_API_URL"), "http://api:8788"), env("API_BRIDGE_ENGINE_SECRET")); err != nil {
		return s, fmt.Errorf("API_BRIDGE_ENGINE_SECRET, ENGINE_API_URL: %w", err)
	}
	if s.health, err = healthAddr(env); err != nil {
		return s, err
	}
	s.state = or(env("ENGINE_STATE_DIR"), "/state")
	s.maxAccounts, err = strconv.Atoi(or(env("ENGINE_MAX_ACCOUNTS"), strconv.Itoa(fleet.DefaultMaxAccounts)))
	if err != nil || s.maxAccounts < 1 {
		return s, errors.New("ENGINE_MAX_ACCOUNTS must be a number above 0")
	}
	s.perTick, err = strconv.Atoi(or(env("ENGINE_ACTIONS_PER_TICK"), "0"))
	if err != nil || s.perTick < 0 || s.perTick > engine.MaxActionsPerTick {
		return s, fmt.Errorf("ENGINE_ACTIONS_PER_TICK must be a number from 0 to %d", engine.MaxActionsPerTick)
	}
	return s, nil
}

func serve(ctx context.Context, env func(string) string, stdout io.Writer) error {
	s, err := readSettings(env)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(stdout, nil))
	unlock, err := lock(ctx, s.state)
	if err != nil {
		return err
	}
	defer unlock()
	listener, err := net.Listen("tcp", s.health)
	if err != nil {
		return fmt.Errorf("the health check: %w", err)
	}
	f := &fleet.Fleet{Client: s.client, StateDir: s.state, Clock: wallclock.System{}, Log: log, MaxAccounts: s.maxAccounts, ActionsPerTick: s.perTick}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := f.Health()
		w.Header().Set("Content-Type", "application/json")
		if !h.OK {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(h)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	log.Info("the engine starts", "version", version.Version, "maxAccounts", s.maxAccounts)
	f.Run(ctx)
	log.Info("the engine has ended")
	return nil
}

// lock makes sure that one engine at a time works with this state: two of them
// would start every job twice.
func lock(ctx context.Context, dir string) (unlock func(), err error) {
	deadline := time.Now().Add(lockWait)
	for {
		unlock, ok, err := lockfile.TryLock(filepath.Join(dir, "engine.lock"))
		switch {
		case err != nil:
			return nil, fmt.Errorf("the state folder cannot be written: %w", err)
		case ok:
			return unlock, nil
		case time.Now().After(deadline):
			return nil, errors.New("another engine works with the same state folder")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func healthcheck(ctx context.Context, env func(string) string) error {
	addr, err := healthAddr(env)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/healthz", nil)
	if err != nil {
		return err
	}
	res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the engine does not work: status %d", res.StatusCode)
	}
	return nil
}
