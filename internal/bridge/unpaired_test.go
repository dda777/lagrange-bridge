package bridge

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dda777/lagrange-bridge/internal/site"
)

func (r *prodRig) unpair(code string) {
	r.factory.mu.Lock()
	defer r.factory.mu.Unlock()
	r.factory.unpaired = code
}

func TestNothingActsWhileNotPairedAndReadingsComeFirstAfter(t *testing.T) {
	r := newProdRig(t, "local")
	r.pass(time.Minute)
	n := r.factory.actions()
	r.unpair("not_paired")
	r.pass(time.Minute)
	calls, reads := len(r.factory.calls), r.factory.count("list_industry")
	r.pass(10 * time.Minute) // The jobs end meanwhile.
	r.wantActions(n)
	if got := r.factory.count("list_industry") - reads; got != 20 || len(r.factory.calls)-calls != got {
		t.Errorf("%d readings in 10 minutes: %q", got, r.factory.calls[calls:])
	}
	if s := r.site.last(t); s.Game != "closed" {
		t.Errorf("%+v", s)
	}
	r.loop.writeStatus(true)
	s := r.status()
	if !strings.Contains(s.Game, "`lagrange-bridge pair --produce`") || s.Production.Engine != "not producing: the game cannot be read" || s.Production.Pairing == "ok" {
		t.Errorf("%q %+v", s.Game, s.Production)
	}

	calls = len(r.factory.calls)
	r.unpair("")
	r.pass(2 * time.Minute)
	after := r.factory.calls[calls:]
	act := slices.Index(after, "collect_output")
	if act < 0 || !slices.Contains(after[:act], "list_industry") || !slices.Contains(after[:act], "list_cargo") {
		t.Errorf("%q", after)
	}
}

func TestACallOfTheSiteDoesNotActWhileNotPaired(t *testing.T) {
	r := newProdRig(t, "server")
	r.unpair("not_paired")
	r.start()
	c := r.conn()
	r.hello(c)
	r.posted(1)
	r.call(c, callOne, "start_job", startOne, r.clock.Now())
	if got := r.results(1); got[0] != `not_allowed {}` {
		t.Errorf("%q", got)
	}
	r.wantActions(0)
}

// A new pairing may grant less than the flags need: the game says so at the first
// action, and no second one is tried.
func TestAPairingWithoutProductionIsSaidAndNotTriedAgain(t *testing.T) {
	r := newProdRig(t, "local")
	r.unpair("not_paired")
	r.pass(time.Minute)
	r.unpair("")
	r.factory.mu.Lock()
	r.factory.deny = "start_job"
	r.factory.mu.Unlock()
	r.pass(10 * time.Minute)
	if got := r.factory.count("start_job"); got != 1 {
		t.Errorf("%d starts: %q", got, r.factory.calls)
	}
	r.loop.writeStatus(true)
	if p := r.status().Production; !strings.Contains(p.Engine, "`lagrange-bridge pair --produce`") || !strings.Contains(p.Pairing, "refused") {
		t.Errorf("%+v", p)
	}
	if !slices.Contains(r.site.kinds(), "errors") || r.site.production.State != site.StateRunning {
		t.Errorf("%q", r.site.kinds())
	}
}
