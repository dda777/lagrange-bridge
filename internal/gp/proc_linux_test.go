package gp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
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

func TestEventsKillsTheChildrenToo(t *testing.T) {
	// Both when the program is cancelled and when it exits by itself.
	for name, sleep := range map[string]string{"cancelled": "30s", "exited": "0s"} {
		t.Run(name, func(t *testing.T) {
			pidFile := t.TempDir() + "/pid"
			f := newFake(t, map[string]string{"GP_SLEEP": sleep, "GP_CHILD_PID": pidFile})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ch, err := f.exec().Events(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var pid []byte
			for deadline := time.Now().Add(5 * time.Second); len(pid) == 0; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("no child")
				}
				pid, _ = os.ReadFile(pidFile)
			}
			if sleep == "30s" {
				cancel()
			}
			drain(t, ch)
			for deadline := time.Now().Add(3 * time.Second); running(string(pid)); time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("child %s is still running", pid)
				}
			}
		})
	}
}

func TestEventsDiesWithItsParent(t *testing.T) {
	pidFile := t.TempDir() + "/pid"
	newFake(t, map[string]string{"GP_EVENTS_PARENT": "1", "GP_OWN_PID": pidFile})
	parent := exec.Command(os.Args[0])
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer parent.Process.Kill()
	var pid []byte
	for deadline := time.Now().Add(5 * time.Second); len(pid) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no events process")
		}
		pid, _ = os.ReadFile(pidFile)
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	for deadline := time.Now().Add(3 * time.Second); running(string(pid)); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("events process %s outlived the bridge", pid)
		}
	}
}

func TestACallDiesWithItsParent(t *testing.T) {
	pidFile := t.TempDir() + "/pid"
	newFake(t, map[string]string{"GP_CALL_PARENT": "1", "GP_OWN_PID": pidFile})
	parent := exec.Command(os.Args[0])
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer parent.Process.Kill()
	var pid []byte
	for deadline := time.Now().Add(5 * time.Second); len(pid) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no call")
		}
		pid, _ = os.ReadFile(pidFile)
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	for deadline := time.Now().Add(3 * time.Second); running(string(pid)); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the call %s outlived the bridge", pid)
		}
	}
}
