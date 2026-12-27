package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dda777/lagrange-bridge/internal/lockfile"
)

// gameLocks is where the locks of games are. Replaced by tests.
var gameLocks = lockDir()

// lockDir is a folder that is the same for every run of one user, whatever its
// environment says.
func lockDir() string {
	if runtime.GOOS == "windows" {
		return os.TempDir()
	}
	if dir := fmt.Sprintf("/run/user/%d", os.Getuid()); runtime.GOOS == "linux" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
	}
	return "/tmp"
}

// lockGame keeps two bridges with different config folders from working with one
// game, which command names.
func lockGame(command []string) (unlock func(), ok bool, err error) {
	path := strings.Join(command, "\x00")
	// As exec does: a bare name is looked for in PATH, not in the current folder.
	if found, err := exec.LookPath(path); err == nil {
		path = found
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if runtime.GOOS == "windows" {
		path = strings.ToLower(path)
	}
	sum := sha256.Sum256([]byte(path))
	return lockfile.TryLock(filepath.Join(gameLocks, fmt.Sprintf("lagrange-bridge-%d-%x.lock", os.Getuid(), sum[:8])))
}
