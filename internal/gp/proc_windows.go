package gp

import "os/exec"

// killTree keeps the default cancellation, which kills the process: on Windows
// ghostprotocol is started directly, without a wrapper.
func killTree(*exec.Cmd) {}
