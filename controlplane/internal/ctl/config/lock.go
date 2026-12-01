//go:build unix

package config

import (
	"fmt"
	"os"
	"syscall"
)

// lock takes an exclusive advisory lock on path, creating it 0600, and
// returns the function that releases it.
func lock(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening lock file %s: %w", path, err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}

	// Closing the file releases the flock.
	return f.Close, nil
}
