// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package secret plans an environment's Secrets before anything is
// rendered: the one stateful phase between resolving a stack and rendering
// it.
//
// [Plan] reads what already exists in the cluster and makes only what is
// missing or must rotate: random values, TLS certificates signed by the
// environment's own certificate authority, and values the caller supplies
// by name. Everything after it is pure: rendering reads the plan's
// fingerprints, so a pod rolls exactly when a secret it uses changes.
//
// A plan never prints a value. Its String, GoString and MarshalJSON show
// names, keys, actions and fingerprints only, and [Info] carries no data.
package secret

import (
	"context"
	"io"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Reader reads Secrets from the environment's cluster.
type Reader interface {
	// Secret returns the named Secret, or nil and no error when it does not
	// exist. It never creates anything.
	Secret(ctx context.Context, namespace, name string) (*corev1.Secret, error)
}

// Clock tells the time.
type Clock interface {
	Now() time.Time
}

// Deps are Plan's dependencies.
type Deps struct {
	// Reader reads existing Secrets. Required.
	Reader Reader
	// Clock decides validity and rotation. Required.
	Clock Clock
	// Rand supplies generated values and certificate serial numbers.
	// Required. Key pairs come from the Go runtime's own secure source,
	// which since Go 1.26 cannot be replaced outside tests.
	Rand io.Reader
	// Env returns the value of an env source by variable name. The library
	// never reads the process environment; the caller decides where values
	// come from. Nil means no env sources can be satisfied.
	Env func(name string) (string, bool)
}

// Options tune Plan.
type Options struct {
	// Selection names the services being brought up. Empty means all of
	// them. A TLS certificate that must rotate is refused when a service
	// that uses it is outside the selection, since that service would keep
	// trusting the old one.
	Selection []string
	// Adopt takes over an existing Secret that does not carry the identity's
	// labels. Without it such a Secret is refused.
	Adopt bool
}

// Kind is where a planned Secret's data comes from.
type Kind string

// The kinds.
const (
	KindGenerated Kind = "generated"
	KindTLS       Kind = "tls"
	KindEnv       Kind = "env"
	// KindAuthority is the environment's certificate authority.
	KindAuthority Kind = "authority"
	// KindExternal is a Secret the stack refers to but does not make. It
	// must already exist, and the plan never writes it.
	KindExternal Kind = "external"
)

// Action is what applying the plan does to a Secret.
type Action string

// The actions.
const (
	// Keep leaves the Secret as it is.
	Keep Action = "keep"
	// Create makes a Secret that does not exist.
	Create Action = "create"
	// Replace writes new data over an existing Secret: a rotation, or a
	// changed env value.
	Replace Action = "replace"
)

// The validity of an environment's certificate authority, and the share of
// any certificate's lifetime left at which it is renewed.
const (
	AuthorityValidity = 365 * 24 * time.Hour
	renewDivisor      = 3
)
