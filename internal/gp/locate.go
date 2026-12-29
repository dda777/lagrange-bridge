package gp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dda777/lagrange-bridge/internal/statefile"
)

const (
	// pathEnv names the environment variable with the path to ghostprotocol.
	pathEnv = "LAGRANGE_GP"
	// rememberFile keeps, in the config folder, the last path pathEnv named.
	rememberFile = "gp-path"
	// programName is looked for in PATH.
	programName = "ghostprotocol"
)

var ErrNotFound = errors.New("ghostprotocol not found")

// Locate returns the command that starts ghostprotocol, with the path as a
// single argv element, so spaces in it are safe. The first of these wins:
// pathEnv, the path remembered in dir, the default file of this system in dir,
// PATH. What pathEnv names is taken as it is, the others only if they can be
// run. The game folder is not searched.
func Locate(dir string) ([]string, error) {
	if path := os.Getenv(pathEnv); path != "" {
		return []string{path}, nil
	}
	looked := []string{pathEnv + " (not set)"}
	try := func(path, what string) []string {
		if found, err := runnable(path); err == nil {
			return []string{found}
		}
		looked = append(looked, what)
		return nil
	}

	file := filepath.Join(dir, rememberFile)
	switch data, err := os.ReadFile(file); {
	case errors.Is(err, fs.ErrNotExist):
		looked = append(looked, file+" (nothing remembered)")
	case err != nil:
		looked = append(looked, file+" (cannot be read)")
	default:
		path := strings.TrimSpace(string(data))
		if command := try(path, path+" (remembered in "+file+", cannot be run)"); command != nil {
			return command, nil
		}
	}
	if defaultFile != "" {
		path := filepath.Join(dir, defaultFile)
		if command := try(path, path); command != nil {
			return command, nil
		}
	}
	if command := try(programName, programName+" in PATH"); command != nil {
		return command, nil
	}
	return nil, fmt.Errorf("%w: looked at %s; set %s to the full path of %s", ErrNotFound, strings.Join(looked, ", "), pathEnv, hint)
}

// Remember stores in dir the path pathEnv names, so that later starts without it
// find the program. A path that cannot be run does not replace the stored one.
func Remember(dir string) error {
	path := os.Getenv(pathEnv)
	if path == "" {
		return nil
	}
	found, err := runnable(path)
	if err != nil {
		return nil
	}
	return statefile.Write(filepath.Join(dir, rememberFile), []byte(found+"\n"))
}

// runnable gives the full path of a program. As exec does, it looks for a bare
// name in PATH.
func runnable(path string) (string, error) {
	found, err := exec.LookPath(path)
	if err != nil {
		return "", err
	}
	return filepath.Abs(found)
}
