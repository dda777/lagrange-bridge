package gp

import (
	"context"
	"encoding/json"
	"fmt"
)

// Clients returns how many game clients are running. It needs no client and no
// pairing, so it can be polled while the game is closed.
func Clients(ctx context.Context) (int, error) {
	command, err := Locate()
	if err != nil {
		return 0, err
	}
	result, err := run(ctx, append(command, "list"), nil, DefaultTimeout)
	if err != nil {
		return 0, err
	}
	if result.exit != 0 {
		return 0, fmt.Errorf("%w: exit status %d", ErrExitStatus, result.exit)
	}
	var clients []json.RawMessage
	if err := json.Unmarshal(result.stdout, &clients); err != nil || clients == nil {
		return 0, fmt.Errorf("%w: list did not print an array", ErrNoReply)
	}
	return len(clients), nil
}
