package gp

import "os"

// Locate returns the command that starts ghostprotocol. The game folder is not
// searched: the pilot names the file.
func Locate() ([]string, error) {
	return fromEnv(os.Getenv, "ghostprotocol.exe in the game client folder")
}
