package gp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	usageReply = `{"data":{"code":"usage","detail":{"kind":"UnknownEvent","known_events":["came_to_rest","industry_job_ready"],"unknown":["server_shutdown"]}},"message":"unknown event (not in the catalog or outside --groups): server_shutdown"}`
	// readyLine is a line the live game streamed.
	readyLine = `{"event":"industry_job_ready","time":1798332733.636,"payload":{"ended_early":false,"job_id":111111,"module_id":2222222,"runs":25.0,"runs_made":25.0}}`
)

// The test binary doubles as a fake ghostprotocol when GP_HELPER is set.
func TestMain(m *testing.M) {
	if os.Getenv("GP_HELPER") == "1" {
		fakeGP()
		return
	}
	os.Exit(m.Run())
}

func fakeGP() {
	// A bridge of its own that subscribes to the events and waits to be killed.
	if os.Getenv("GP_EVENTS_PARENT") == "1" {
		os.Unsetenv("GP_EVENTS_PARENT")
		os.Setenv("GP_SLEEP", "30s")
		if _, err := (Exec{Command: []string{os.Args[0]}}).Events(context.Background()); err != nil {
			os.Exit(1)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	// A bridge of its own that makes a call and waits to be killed.
	if os.Getenv("GP_CALL_PARENT") == "1" {
		os.Unsetenv("GP_CALL_PARENT")
		os.Setenv("GP_SLEEP", "30s")
		_, _ = (Exec{Command: []string{os.Args[0]}}).Call(context.Background(), "list_industry", nil)
		os.Exit(0)
	}
	if p := os.Getenv("GP_OWN_PID"); p != "" {
		os.WriteFile(p, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	appendLine(os.Getenv("GP_LAUNCHES"), strings.Join(os.Args[1:], " "))
	switch os.Getenv("GP_MODE") {
	case "usage":
		io.WriteString(os.Stdout, usageReply+"\n")
		os.Exit(2)
	case "linger":
		// Prints, stays, prints again and stays.
		for _, step := range []string{"", "_LATE"} {
			io.WriteString(os.Stdout, os.Getenv("GP_STDOUT"+step))
			d, _ := time.ParseDuration(os.Getenv("GP_LINGER"))
			time.Sleep(d)
		}
		os.Exit(0)
	case "exit0":
		os.Exit(0)
	case "stream":
		io.WriteString(os.Stdout, readyLine+"\n"+readyLine+"\n")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	stdin, _ := io.ReadAll(os.Stdin)
	if p := os.Getenv("GP_STDIN"); p != "" {
		os.WriteFile(p, stdin, 0o600)
	}
	if p := os.Getenv("GP_CHILD_PID"); p != "" {
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "GP_CHILD_PID=", "GP_SLEEP=30s")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err == nil {
			os.WriteFile(p, []byte(strconv.Itoa(child.Process.Pid)), 0o600)
		}
	}
	if d, err := time.ParseDuration(os.Getenv("GP_SLEEP")); err == nil {
		time.Sleep(d)
	}
	if stream := os.Getenv("GP_FLOOD"); stream != "" {
		flood(stream)
	}
	if p := os.Getenv("GP_FILE"); p != "" {
		b, _ := os.ReadFile(p)
		os.Stdout.Write(b)
	}
	io.WriteString(os.Stdout, os.Getenv("GP_STDOUT"))
	io.WriteString(os.Stderr, os.Getenv("GP_STDERR"))
	code, _ := strconv.Atoi(os.Getenv("GP_EXIT"))
	os.Exit(code)
}

// flood writes far more than any limit and then hangs, so that only a kill
// ends the process early.
func flood(stream string) {
	w := os.Stdout
	if stream == "stderr" {
		w = os.Stderr
	}
	chunk := []byte(strings.Repeat("x", 64<<10))
	for range 17 << 4 {
		if _, err := w.Write(chunk); err != nil {
			break
		}
	}
	time.Sleep(30 * time.Second)
}

func appendLine(path, line string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	io.WriteString(f, line+"\n")
}

type fake struct {
	t        *testing.T
	launches string
	stdin    string
}

func newFake(t *testing.T, env map[string]string) *fake {
	t.Helper()
	dir := t.TempDir()
	f := &fake{t: t, launches: dir + "/launches", stdin: dir + "/stdin"}
	t.Setenv("GP_HELPER", "1")
	t.Setenv("GP_LAUNCHES", f.launches)
	t.Setenv("GP_STDIN", f.stdin)
	for k, v := range env {
		t.Setenv(k, v)
	}
	return f
}

func (f *fake) exec() Exec {
	return Exec{Command: []string{os.Args[0]}, Timeout: 20 * time.Second}
}

func (f *fake) argv() []string {
	b, err := os.ReadFile(f.launches)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func (f *fake) request() (command string, args map[string]json.RawMessage) {
	b, err := os.ReadFile(f.stdin)
	if err != nil {
		f.t.Fatal(err)
	}
	var r struct {
		Command   string                     `json:"command"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		f.t.Fatalf("stdin %q: %v", b, err)
	}
	if r.Arguments == nil {
		f.t.Fatalf("stdin %q has no arguments object", b)
	}
	return r.Command, r.Arguments
}
