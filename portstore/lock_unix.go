// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package portstore

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// lockPoll is how often a held lock is retried.
const lockPoll = 10 * time.Millisecond

// lock takes an flock on path, exclusive or shared, retrying until it is
// free or ctx is done. The returned function releases it.
func lock(ctx context.Context, path string, exclusive bool) (func() error, error) {
	// A reader never creates the lock file. Without one no writer has run, and
	// a writer that starts now replaces the record by rename, so the reader
	// sees the old record or the new one.
	flags := os.O_RDONLY
	if exclusive {
		flags = os.O_CREATE | os.O_RDWR
	}
	f, err := os.OpenFile(path, flags, 0o600) //nolint:gosec // the caller chose this path
	if err != nil {
		if !exclusive && errors.Is(err, os.ErrNotExist) {
			return func() error { return nil }, nil
		}
		return nil, err
	}
	fd := int(f.Fd()) //nolint:gosec // a descriptor fits in an int
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		err := syscall.Flock(fd, how|syscall.LOCK_NB)
		if err == nil {
			return func() error {
				return errors.Join(syscall.Flock(fd, syscall.LOCK_UN), f.Close())
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, errors.Join(err, f.Close())
		}
		t.Reset(lockPoll)
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), f.Close())
		case <-t.C:
		}
	}
}
