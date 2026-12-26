package auth

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	// lockWait is longer than the longest refresh.
	lockWait = 90 * time.Second
	lockPoll = 50 * time.Millisecond
)

// lockFile takes the lock of dir, shared by all processes of this user. The
// system releases it if the process dies.
func lockFile(ctx context.Context, dir string) (func(), error) {
	if err := ownerOnlyDir(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "refresh.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	for {
		locked, err := tryLock(f)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("locking %s: %w", f.Name(), err)
		}
		if locked {
			// Closing the file releases the lock.
			return func() { _ = f.Close() }, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("waiting for another lagrange-bridge: %w", ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}
