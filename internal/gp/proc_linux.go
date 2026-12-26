package gp

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// killTree makes cancellation kill the whole process group: the wrapper script
// starts Wine, and Wine leaves children behind.
func killTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}

// dieWithParent has the system kill the child if this program dies without
// cancelling it. It is called after killTree.
func dieWithParent(cmd *exec.Cmd) { cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL }
