package gp

import (
	"errors"
	"fmt"
)

// pathEnv names the environment variable with the path to ghostprotocol.
const pathEnv = "LAGRANGE_GP"

var ErrNotFound = errors.New("ghostprotocol not found")

// fromEnv returns the path as a single argv element, so spaces in it are safe.
func fromEnv(getenv func(string) string, hint string) ([]string, error) {
	if path := getenv(pathEnv); path != "" {
		return []string{path}, nil
	}
	return nil, fmt.Errorf("%w: set %s to the full path of %s", ErrNotFound, pathEnv, hint)
}
