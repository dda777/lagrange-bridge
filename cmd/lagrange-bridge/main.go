// Command lagrange-bridge sends the state of a pilot's production to
// lagrange.social.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf16"

	"github.com/dda777/lagrange-bridge/internal/auth"
	"github.com/dda777/lagrange-bridge/internal/site"
	"github.com/dda777/lagrange-bridge/internal/version"
)

const usage = `usage:
  lagrange-bridge pair [--produce] [--loot]
  lagrange-bridge link [--name <name>] [--produce] [--loot] [--force]
  lagrange-bridge run [--produce [--engine server|local] [--only <module id>,...] [--actions-per-tick <n>] [--action-pause <time>]] [--loot]
  lagrange-bridge status
  lagrange-bridge log [-n <lines>]
  lagrange-bridge version
`

// maxName is the site's limit, counted in UTF-16 units.
const maxName = 40

// defaultName is not the hostname: that often holds the name of the user.
const defaultName = "bridge"

// Replaced by tests.
var linkOptions []auth.LinkOption

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first interrupt the second one ends the program at once.
	context.AfterFunc(ctx, stop)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 1
	}
	var err error
	switch command, rest := args[0], args[1:]; command {
	case "link":
		err = link(ctx, rest, stdout, stderr)
	case "pair":
		err = pair(ctx, rest, stdout, stderr)
	case "run":
		err = runBridge(ctx, rest, stdout, stderr)
	case "status":
		err = showStatus(rest, stdout, stderr)
	case "log":
		err = showLog(rest, stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, version.String())
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", command, usage)
		return 1
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(stderr, "interrupted")
		return 1
	case err != nil:
		var network *site.NetworkError
		if errors.As(err, &network) {
			err = network
		}
		fmt.Fprintln(stderr, "error:", printable(err.Error()))
		return exitCode(err)
	}
	return 0
}

func link(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("link", flag.ContinueOnError)
	flags.SetOutput(stderr)
	name := flags.String("name", defaultName, "name of this computer shown on the site")
	produce := flags.Bool("produce", false, "also ask to start production jobs")
	loot := flags.Bool("loot", false, "also ask to pick up objects near the ship")
	force := flags.Bool("force", false, "link again, replacing the stored tokens")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}

	client, err := site.FromEnv(version.Version)
	if err != nil {
		return err
	}
	dir, err := auth.ConfigDir()
	if err != nil {
		return err
	}
	store := auth.OpenStore(dir)
	if !*force {
		switch _, err := store.Load(); {
		case err == nil:
			return errors.New("this bridge is already linked, use --force to link it again")
		case !errors.Is(err, auth.ErrNoTokens):
			return fmt.Errorf("%w (use --force to link again)", err)
		}
	}

	scope := []string{"bridge:read"}
	if *produce {
		scope = append(scope, "bridge:produce")
	}
	if *loot {
		scope = append(scope, "bridge:loot")
	}
	tokens, err := auth.Link(ctx, client, deviceName(*name), scope, func(userCode, uri string) {
		fmt.Fprintf(stdout, "Your code: %s\nOpen %s and confirm that the site shows the same code.\nWaiting...\n", userCode, uri)
	}, linkOptions...)
	var api *site.APIError
	if *loot && errors.As(err, &api) && api.Code == "invalid_scope" {
		return errors.New("this server does not offer picking up objects yet, run link without --loot")
	}
	if *produce && errors.As(err, &api) && api.Code == "invalid_scope" {
		return errors.New("this server does not offer production yet, run link without --produce")
	}
	if err != nil {
		return err
	}
	// The pilot has approved: an interrupt must not lose the tokens now.
	if err := save(context.WithoutCancel(ctx), store, tokens, stderr); err != nil {
		return fmt.Errorf("saving the tokens: %w", err)
	}
	may := []string{"The bridge is linked"}
	if slices.Contains(tokens.Scope, "bridge:produce") {
		may = append(may, "may start production jobs")
	}
	if slices.Contains(tokens.Scope, "bridge:loot") {
		may = append(may, "may pick up objects when you click on the site")
	}
	fmt.Fprintln(stdout, strings.Join(may, " and ")+".")
	return nil
}

// save waits for a running bridge to finish its refresh, which would otherwise
// overwrite the new link. Without the lock the tokens are saved all the same:
// the pilot has approved them and they cannot be asked for again.
func save(ctx context.Context, store auth.Store, tokens auth.Tokens, stderr io.Writer) error {
	unlock, err := store.Lock(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "warning: saving the link without the lock:", err)
	} else {
		defer unlock()
	}
	return store.Save(tokens)
}

// deviceName makes a name the site accepts: no control or format characters,
// at most 40 units.
func deviceName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf) {
			return -1
		}
		return r
	}, name)
	var short strings.Builder
	units := 0
	for _, r := range strings.TrimSpace(name) {
		if units += utf16.RuneLen(r); units > maxName {
			break
		}
		short.WriteRune(r)
	}
	if name = strings.TrimSpace(short.String()); name != "" {
		return name
	}
	return defaultName
}
