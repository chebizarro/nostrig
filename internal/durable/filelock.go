package durable

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrLockTimeout reports that another holder kept the advisory lock for the
// whole acquisition window. Callers translate it to their own sentinel so the
// exact reason survives an errors.Is check at the boundary.
var ErrLockTimeout = errors.New("durable: advisory lock timed out")

const lockPollInterval = 5 * time.Millisecond

// FileLock takes an exclusive advisory (flock) lock on path, creating the lock
// file if it does not exist, and returns a release func that unlocks and closes
// it.
//
// A positive timeout polls LOCK_EX|LOCK_NB so a stuck holder surfaces as
// ErrLockTimeout instead of an unbounded hang, and ctx cancellation is honoured
// during the wait between polls. A non-positive timeout blocks on LOCK_EX until
// the lock is acquired, which is what a caller with no deadline and no context
// wants.
//
// It is the shared write-side of the durable state files: the mutation queue,
// epoch custody, the outbox and relay-health all guard a JSONFile
// read-modify-write with the same lock, and previously each hand-rolled it.
func FileLock(ctx context.Context, path string, timeout time.Duration) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("secure lock: %w", err)
	}
	release := func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}

	if timeout <= 0 {
		if err := ctx.Err(); err != nil {
			_ = file.Close()
			return nil, err
		}
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		return release, nil
	}

	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return release, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			_ = file.Close()
			return nil, ctxErr
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			return nil, ErrLockTimeout
		}
		timer := time.NewTimer(lockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = file.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
