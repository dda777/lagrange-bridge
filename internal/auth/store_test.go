package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

var sample = Tokens{Access: "lgo_a", Refresh: "lgor_r", IssuedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ExpiresIn: time.Hour, Issuer: "https://lagrange.social/api", Scope: []string{"bridge:read"}}

func saveAndLoad(t *testing.T, s Store) {
	t.Helper()
	if _, err := s.Load(); !errors.Is(err, ErrNoTokens) {
		t.Fatalf("empty store: %v", err)
	}
	if err := s.Clear(); err != nil {
		t.Fatalf("clear empty store: %v", err)
	}
	if err := s.Save(sample); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Load(); err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatalf("%+v %v", got, err)
	}
}

func cleared(t *testing.T, s Store) {
	t.Helper()
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(); !errors.Is(err, ErrNoTokens) {
		t.Fatalf("after clear: %v", err)
	}
}

func TestKeyringStore(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	s := OpenStore(dir)
	saveAndLoad(t, s)
	if _, err := os.Stat(filepath.Join(dir, "token.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("token file next to a working keyring: %v", err)
	}
	if v, err := keyring.Get("lagrange-bridge", "default"); err != nil || !contains(v, "lgor_r") {
		t.Errorf("keyring entry: %v", err)
	}
	if users, _ := keyring.ListUsers("lagrange-bridge"); !reflect.DeepEqual(users, []string{"default"}) {
		t.Errorf("keyring users %v", users)
	}
	cleared(t, s)
}

func TestFileFallback(t *testing.T) {
	keyring.MockInitWithError(errors.New("no secret service"))
	dir := filepath.Join(t.TempDir(), "config")
	s := OpenStore(dir)
	saveAndLoad(t, s)
	path := filepath.Join(dir, "token.json")
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{path: 0o600, dir: 0o700} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("%s mode %o", p, got)
			}
		}
	}
	if err := s.Save(sample); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("temporary files left: %v", entries)
	}
	cleared(t, s)
}

// A keyring that stops accepting values must not bring back an older pair:
// presenting its refresh token would revoke the link.
func TestKeyringFailsOnSave(t *testing.T) {
	keyring.MockInit()
	dir := t.TempDir()
	s := OpenStore(dir).(*store)
	old := sample
	old.Refresh = "lgor_older"
	if err := s.Save(old); err != nil {
		t.Fatal(err)
	}
	keyring.MockInitWithError(errors.New("locked"))
	if err := s.Save(sample); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Load(); err != nil || got.Refresh != "lgor_r" {
		t.Fatalf("%q %v", got.Refresh, err)
	}
	keyring.MockInit()
	if err := s.Save(sample); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "token.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale token file left: %v", err)
	}
}

func TestDamagedFile(t *testing.T) {
	keyring.MockInitWithError(errors.New("no secret service"))
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token.json"), []byte("lgor_secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := OpenStore(dir).Load()
	if err == nil || errors.Is(err, ErrNoTokens) || contains(err.Error(), "lgor_secret") {
		t.Fatalf("%v", err)
	}
}

func TestKeyringReadError(t *testing.T) {
	keyring.MockInit()
	s := OpenStore(t.TempDir())
	locked := errors.New("locked")
	keyring.MockInitWithError(locked)
	if _, err := s.Load(); !errors.Is(err, locked) {
		t.Fatalf("%v", err)
	}
	if err := s.Clear(); !errors.Is(err, locked) {
		t.Fatalf("%v", err)
	}
}

func TestConfigDir(t *testing.T) {
	t.Setenv("LAGRANGE_BRIDGE_HOME", "/somewhere")
	if got, err := ConfigDir(); err != nil || got != "/somewhere" {
		t.Fatalf("%q %v", got, err)
	}
	t.Setenv("LAGRANGE_BRIDGE_HOME", "")
	base, err := os.UserConfigDir()
	if err != nil {
		t.Skip(err)
	}
	if got, err := ConfigDir(); err != nil || got != filepath.Join(base, "lagrange-bridge") {
		t.Fatalf("%q %v", got, err)
	}
}

func TestTokensAreRedactedWhenPrinted(t *testing.T) {
	secret := sample
	secret.Access, secret.Refresh = "lgo_AAAsecret", "lgor_BBBsecret"
	printed := fmt.Sprintf("%v %+v %#v %s %v %+v", secret, secret, secret, secret, &secret, []Tokens{secret})
	if contains(printed, "AAAsecret") || contains(printed, "BBBsecret") || !contains(printed, "redacted") || !contains(printed, sample.Issuer) || contains(printed, "lgo") {
		t.Errorf("%s", printed)
	}
	data, err := json.Marshal(secret)
	if err != nil || !contains(string(data), "AAAsecret") || !contains(string(data), "BBBsecret") {
		t.Errorf("stored form lost the values: %v", err)
	}
}

func TestFileStoreTightensFolderAndRemovesLeftovers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix modes")
	}
	keyring.MockInitWithError(errors.New("no secret service"))
	dir := t.TempDir()
	s := OpenStore(dir)
	leftover := filepath.Join(dir, "token-123.tmp")
	for name, act := range map[string]func() error{"save": func() error { return s.Save(sample) }, "clear": s.Clear} {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(leftover, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := act(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: leftover kept", name)
		}
		if name == "save" {
			if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("folder mode %v %v", info.Mode(), err)
			}
		}
	}
}

func TestLockIsExclusiveAndHonoursContext(t *testing.T) {
	keyring.MockInit()
	dir := filepath.Join(t.TempDir(), "config")
	unlock, err := OpenStore(dir).Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	other := OpenStore(dir)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := other.Lock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second lock: %v", err)
	}
	unlock()
	again, err := other.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestNoFileAndNoKeyringIsNotTheSameAsUnlinked(t *testing.T) {
	keyring.MockInitWithError(errors.New("no session bus yet"))
	t.Cleanup(keyring.MockInit)
	_, err := OpenStore(t.TempDir()).Load()
	if !errors.Is(err, ErrKeyringUnavailable) || !errors.Is(err, ErrNoTokens) {
		t.Errorf("%v", err)
	}
	keyring.MockInit()
	if _, err := OpenStore(t.TempDir()).Load(); errors.Is(err, ErrKeyringUnavailable) || !errors.Is(err, ErrNoTokens) {
		t.Errorf("working keyring: %v", err)
	}
}
