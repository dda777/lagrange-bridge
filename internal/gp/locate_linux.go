package gp

import "os"

// Locate returns the command that starts ghostprotocol.
func Locate() ([]string, error) {
	return fromEnv(os.Getenv, "the script that runs ghostprotocol.exe through Wine (for example ghostprotocol.sh)")
}
