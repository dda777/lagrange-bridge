package lockfile

import (
	"path/filepath"
	"testing"
)

func TestOneHolderAtATime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, ok, err := TryLock(path)
	if !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if _, ok, err := TryLock(path); ok || err != nil {
		t.Fatalf("second holder: %v %v", ok, err)
	}
	unlock()
	again, ok, err := TryLock(path)
	if !ok || err != nil {
		t.Fatalf("after unlock: %v %v", ok, err)
	}
	again()
}
