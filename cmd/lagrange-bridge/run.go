package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/bridge"
	"github.com/dda777/lagrange-bridge/internal/gp"
	"github.com/dda777/lagrange-bridge/internal/journal"
	"github.com/dda777/lagrange-bridge/internal/lockfile"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/version"
)

// Exit codes a service manager must not restart after.
const (
	exitUnlinked = 2
	exitReplaced = 3
)

// staleAfter is the age from which a status file is of a bridge that is gone.
const staleAfter = time.Minute

func exitCode(err error) int {
	switch {
	// Before ErrNoTokens, which it is too: a service manager is to try again.
	case errors.Is(err, auth.ErrKeyringUnavailable):
		return 1
	case errors.Is(err, bridge.ErrReplaced):
		return exitReplaced
	case errors.Is(err, bridge.ErrRevoked), errors.Is(err, auth.ErrUnlinked), errors.Is(err, auth.ErrNoTokens), errors.Is(err, auth.ErrWrongSite):
		return exitUnlinked
	}
	return 1
}

// noArgs parses flags and refuses anything else.
func noArgs(flags *flag.FlagSet, args []string, stderr io.Writer) error {
	flags.SetOutput(stderr)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return nil
}

// game gives the local program, with every call written to the journal in dir.
func game(dir string) (gp.Exec, *journal.Journal, error) {
	command, err := gp.Locate(dir)
	if err != nil {
		return gp.Exec{}, nil, err
	}
	// Without the remembered path this start works all the same.
	_ = gp.Remember(dir)
	j := journal.New(dir)
	return gp.Exec{Command: command, OnCall: j.Record}, j, nil
}

// eventsLine says whether the game's events are flowing.
func eventsLine(e *bridge.EventsStatus) string {
	switch {
	case e == nil:
		return "not subscribed"
	case e.State == "unavailable":
		return e.State + ": " + e.Message
	case e.State == "waiting":
		return "waiting for the game"
	case e.State != "ok":
		return e.State
	case e.Last == nil:
		return "ok, none yet"
	}
	return "ok, last " + e.Last.Local().Format("15:04")
}

// printable replaces control and format characters: the text may come from the
// game, the site or a program's error output.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			return ' '
		}
		return r
	}, s)
}

func runBridge(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	options, err := runFlags(args, stderr)
	if err != nil {
		return err
	}
	dir, err := auth.ConfigDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, ok, err := lockfile.TryLock(filepath.Join(dir, "run.lock"))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("lagrange-bridge run is already running on this computer")
	}
	defer unlock()
	logger := log.New(stdout, "", 0)
	loop := &bridge.Loop{
		StateDir: dir, Version: version.Version,
		Log: func(format string, args ...any) { logger.Print(printable(fmt.Sprintf(format, args...))) },
	}
	// What keeps the bridge from starting replaces the status of the last run.
	started := false
	defer func() {
		if err != nil && !started {
			loop.Abort(err)
		}
	}()
	client, err := site.FromEnv(version.Version)
	if err != nil {
		return err
	}
	store := auth.OpenStore(dir)
	if _, err := store.Load(); err != nil {
		return err
	}
	exec, j, err := game(dir)
	if err != nil {
		return err
	}
	unlockGame, ok, err := lockGame(exec.Command)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("lagrange-bridge run is already running for this game (LAGRANGE_GP)")
	}
	defer unlockGame()
	source := &auth.Source{Store: store, Client: client}
	loop.Clients, loop.Events, loop.Site = exec.Clients, exec, client
	loop.Auth, loop.Journal = source, j
	if err := setUpProduction(loop, options, dir, exec, client, source, j); err != nil {
		return err
	}
	logger.Printf("lagrange-bridge %s is running, stop it with Ctrl+C", version.Version)
	if options.produce {
		logger.Print("It may start and collect production jobs. To stop that, press Pause on the site or Ctrl+C here.")
	}
	if options.loot {
		logger.Print("It reads what lies near your ship and picks up what you click on the site.")
	}
	started = true
	return loop.Run(ctx)
}

func pair(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("pair", flag.ContinueOnError)
	produce := flags.Bool("produce", false, "also ask to run production jobs and move cargo")
	loot := flags.Bool("loot", false, "also ask to pick up objects near the ship")
	if err := noArgs(flags, args, stderr); err != nil {
		return err
	}
	dir, err := auth.ConfigDir()
	if err != nil {
		return err
	}
	exec, _, err := game(dir)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "Click Allow in the game window.")
	return exec.Pair(ctx, *produce, *loot, stdout, stderr)
}

func showStatus(args []string, stdout, stderr io.Writer) error {
	if err := noArgs(flag.NewFlagSet("status", flag.ContinueOnError), args, stderr); err != nil {
		return err
	}
	dir, err := auth.ConfigDir()
	if err != nil {
		return err
	}
	s, err := bridge.ReadStatus(dir)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stdout, "bridge is not running")
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the status: %w", err)
	}
	if s.Stopped || time.Since(s.At) > staleAfter {
		fmt.Fprintln(stdout, "bridge is not running")
		if s.LastError != "" {
			fmt.Fprintf(stdout, "last error: %s\n", printable(s.LastError))
		}
		return nil
	}
	sent := "never"
	if s.LastPostAt != nil {
		sent = s.LastPostAt.Local().Format(time.DateTime)
	}
	fmt.Fprintf(stdout, "site: %s\ngame: %s\nlast sent: %s\nversion: %s\n", printable(s.Site), printable(s.Game), sent, printable(s.Version))
	fmt.Fprintf(stdout, "events: %s\n", printable(eventsLine(s.Events)))
	if s.Calls != "" {
		fmt.Fprintf(stdout, "calls of the site: %s\n", printable(s.Calls))
	}
	showProduction(stdout, s.Production)
	if s.LastError != "" {
		fmt.Fprintf(stdout, "last error: %s\n", printable(s.LastError))
	}
	return nil
}

func showLog(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("log", flag.ContinueOnError)
	n := flags.Int("n", 50, "how many lines")
	if err := noArgs(flags, args, stderr); err != nil {
		return err
	}
	dir, err := auth.ConfigDir()
	if err != nil {
		return err
	}
	lines, err := journal.Tail(dir, *n)
	if err != nil {
		return err
	}
	for _, line := range lines {
		fmt.Fprintln(stdout, line)
	}
	return nil
}
