package auth

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/dda777/lagrange-bridge/internal/lockfile"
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
	path := filepath.Join(dir, "refresh.lock")
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	for {
		unlock, ok, err := lockfile.TryLock(path)
		if err != nil {
			return nil, err
		}
		if ok {
			return unlock, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for another lagrange-bridge: %w", ctx.Err())
		case <-time.After(lockPoll):
		}
	}
}
