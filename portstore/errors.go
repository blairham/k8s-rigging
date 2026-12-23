// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package portstore

import "fmt"

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// The sentinel errors.
const (
	// ErrNoPath means New was given no path.
	ErrNoPath Error = "portstore: no path"
	// ErrNoEnv means Allocate was given no environment.
	ErrNoEnv Error = "portstore: no environment"
)

// ConflictError means a port asked for is taken: by another environment
// when Holder is set, else by something else on this machine.
type ConflictError struct {
	Holder *Entry
	Port   int
}

func (e *ConflictError) Error() string {
	if e.Holder != nil {
		return fmt.Sprintf("portstore: port %d is held by %s %s/%s", e.Port, e.Holder.Env, e.Holder.Service, e.Holder.Port)
	}
	return fmt.Sprintf("portstore: port %d is in use on this machine", e.Port)
}

// ExhaustedError means no port in the range is free.
type ExhaustedError struct {
	Min, Max int
}

func (e *ExhaustedError) Error() string {
	return fmt.Sprintf("portstore: no free port between %d and %d", e.Min, e.Max)
}

// CorruptError means the record cannot be read. It is never treated as an
// empty record.
type CorruptError struct {
	Path   string
	Reason string
}

func (e *CorruptError) Error() string {
	return fmt.Sprintf("portstore: %s is corrupt: %s", e.Path, e.Reason)
}

// VersionError means the record was written in a format this package does
// not read.
type VersionError struct {
	Path    string
	Version int
}

func (e *VersionError) Error() string {
	return fmt.Sprintf("portstore: %s has format version %d; this package reads %d", e.Path, e.Version, Version)
}
