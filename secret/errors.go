// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package secret

import (
	"fmt"
	"strings"
)

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// The sentinel errors.
const (
	ErrNilSpec     Error = "secret: nil spec"
	ErrMissingDeps Error = "secret: Deps needs a Reader, a Clock and Rand"
)

// ForeignError means a Secret exists without the identity's labels: it was
// not made here, and is refused unless adopting.
type ForeignError struct {
	Namespace, Name string
}

func (e *ForeignError) Error() string {
	return fmt.Sprintf("secret %s/%s exists and was not created by this tool", e.Namespace, e.Name)
}

// MissingEnvError means an env source's variable was not supplied.
type MissingEnvError struct {
	Secret, Variable string
}

func (e *MissingEnvError) Error() string {
	return fmt.Sprintf("secret %s takes its value from %s, which was not supplied", e.Secret, e.Variable)
}

// MissingError means a Secret the stack refers to but does not make is
// absent, or lacks Key.
type MissingError struct {
	Namespace, Name, Key string
}

func (e *MissingError) Error() string {
	if e.Key != "" {
		return fmt.Sprintf("secret %s/%s has no key %q", e.Namespace, e.Name, e.Key)
	}
	return fmt.Sprintf("secret %s/%s does not exist, and the stack does not say how to make it", e.Namespace, e.Name)
}

// RotationError means a Secret must rotate while services that use it are
// outside the selection.
type RotationError struct {
	Secret  string
	Outside []string
}

func (e *RotationError) Error() string {
	return fmt.Sprintf("secret %s must rotate, and %s use it without being brought up",
		e.Secret, strings.Join(e.Outside, ", "))
}
