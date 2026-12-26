package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	service   = "lagrange-bridge"
	user      = "default"
	probeUser = "probe"
)

// ErrNoTokens means the bridge was never linked, or was unlinked.
var ErrNoTokens = errors.New("this bridge is not linked, run `lagrange-bridge link`")

// Tokens is what the site issued to this bridge.
type Tokens struct {
	Access        string    `json:"access"`
	Refresh       string    `json:"refresh"`
	AccessExpires time.Time `json:"access_expires"`
	Scope         []string  `json:"scope"`
}

// Store keeps the tokens between runs.
type Store interface {
	Load() (Tokens, error)
	Save(Tokens) error
	Clear() error
}

// ConfigDir is the folder of the bridge: LAGRANGE_BRIDGE_HOME, or a folder in
// the user's configuration directory.
func ConfigDir() (string, error) {
	if dir := os.Getenv("LAGRANGE_BRIDGE_HOME"); dir != "" {
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, service), nil
}

// store uses the system keyring, and a file when the keyring does not work.
// The file exists only if the latest save went to it, so it is read first.
type store struct {
	file    fileStore
	keyring bool
}

// OpenStore returns the store of this user. A probe value tells whether the
// system keyring works.
func OpenStore(configDir string) Store {
	works := keyring.Set(service, probeUser, probeUser) == nil
	if works {
		// A probe left behind holds nothing secret.
		_ = keyring.Delete(service, probeUser)
	}
	return &store{file: newFileStore(configDir), keyring: works}
}

func (s *store) Load() (Tokens, error) {
	tokens, err := s.file.Load()
	if !errors.Is(err, ErrNoTokens) || !s.keyring {
		return tokens, err
	}
	value, err := keyring.Get(service, user)
	if errors.Is(err, keyring.ErrNotFound) {
		return Tokens{}, ErrNoTokens
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("reading the system keyring: %w", err)
	}
	return decode([]byte(value))
}

func (s *store) Save(t Tokens) error {
	if s.keyring {
		value, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if keyring.Set(service, user, string(value)) == nil {
			if s.file.Clear() == nil {
				return nil
			}
			// A file that cannot be removed must not hold an older pair.
			return s.file.Save(t)
		}
	}
	if err := s.file.Save(t); err != nil {
		return err
	}
	// The file wins over the keyring anyway.
	_ = keyring.Delete(service, user)
	return nil
}

func (s *store) Clear() error {
	fileErr := s.file.Clear()
	err := keyring.Delete(service, user)
	if !s.keyring || errors.Is(err, keyring.ErrNotFound) {
		err = nil
	}
	return errors.Join(fileErr, err)
}

// decode never puts the stored value into its error.
func decode(data []byte) (Tokens, error) {
	var t Tokens
	if json.Unmarshal(data, &t) != nil || t.Refresh == "" {
		return Tokens{}, errors.New("the stored tokens are damaged, run `lagrange-bridge link --force`")
	}
	return t, nil
}
