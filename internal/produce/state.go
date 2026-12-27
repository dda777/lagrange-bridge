package produce

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/dda777/lagrange-bridge/internal/engine"
	"github.com/dda777/lagrange-bridge/internal/statefile"
)

// BrokenText tells the site that Load has failed; the error itself names files.
const BrokenText = "the saved state of the engine cannot be read on this computer: nothing is started or collected. `lagrange-bridge status` names the file"

const (
	engineFile     = "engine.json"
	controllerFile = "controller-id"
)

// StateFile keeps the state of the engine between two runs.
type StateFile struct{ path string }

func NewStateFile(dir string) StateFile { return StateFile{filepath.Join(dir, engineFile)} }

// Load returns the saved state, empty if there is no file. A file that cannot be
// read is an error and never an empty state: that would make the jobs of the
// last run foreign and their work would be done twice.
func (f StateFile) Load() (engine.State, error) {
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return engine.State{}, nil
	}
	var s engine.State
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err == nil && s.Version != engine.StateVersion {
		err = fmt.Errorf("it is of version %d", s.Version)
	}
	if err != nil {
		return engine.State{}, fmt.Errorf("the saved state of the engine cannot be read (%w); if you delete %s, jobs started before count as not started by the bridge", err, f.path)
	}
	return s, nil
}

// Save is engine.Config.Persist: the state is on the disk when it returns.
func (f StateFile) Save(s engine.State) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return statefile.Write(f.path, data)
}

var controllerForm = regexp.MustCompile(`^lagrange-bridge-[0-9a-f]{16}$`)

// ControllerID is the name under which this bridge claims the game's single
// writer. It is made once and says nothing about the pilot.
func ControllerID(dir string) (string, error) {
	path := filepath.Join(dir, controllerFile)
	if data, err := os.ReadFile(path); err == nil && controllerForm.Match(data) {
		return string(data), nil
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	id := "lagrange-bridge-" + hex.EncodeToString(b[:])
	return id, statefile.Write(path, []byte(id))
}
