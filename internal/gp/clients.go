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
	stdout, _, err := run(ctx, append(command, "list"), nil, DefaultTimeout)
	if err != nil {
		return 0, err
	}
	var clients []json.RawMessage
	if err := json.Unmarshal(stdout, &clients); err != nil || clients == nil {
		return 0, fmt.Errorf("%w: list did not print an array", ErrNoReply)
	}
	return len(clients), nil
}
