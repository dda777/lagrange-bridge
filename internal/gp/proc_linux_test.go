package gp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func running(pid string) bool {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return false
	}
	i := bytes.LastIndexByte(stat, ')')
	return i < 0 || i+2 >= len(stat) || (stat[i+2] != 'Z' && stat[i+2] != 'X')
}

func TestTimeoutKillsTheChildrenToo(t *testing.T) {
	pidFile := t.TempDir() + "/pid"
	f := newFake(t, map[string]string{"GP_SLEEP": "30s", "GP_CHILD_PID": pidFile})
	e := f.exec()
	e.Timeout = 2 * time.Second
	if _, err := e.Call(context.Background(), "list_industry", nil); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err=%v", err)
	}
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); running(string(pid)); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("child %s is still running", pid)
		}
	}
}
