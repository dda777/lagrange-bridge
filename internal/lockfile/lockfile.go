// Package lockfile locks a file between the processes of one computer. The
// system releases the lock when its holder dies.
package lockfile

import (
	"fmt"
	"os"
)

// TryLock takes the lock of path without waiting. ok is false if another holder
// has it. The folder of path must exist.
func TryLock(path string) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	ok, err = tryLock(f)
	if err != nil || !ok {
		_ = f.Close()
		if err != nil {
			err = fmt.Errorf("locking %s: %w", path, err)
		}
		return nil, false, err
	}
	// Closing the file releases the lock.
	return func() { _ = f.Close() }, true, nil
}
