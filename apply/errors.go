// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"fmt"
	"strings"

	"github.com/blairham/k8s-rigging/identity"
)

// Error is a constant error, so sentinel errors are immutable values.
type Error string

// Error returns the message.
func (e Error) Error() string { return string(e) }

// The sentinel errors.
const (
	ErrNilPlan           Error = "apply: nil plan"
	ErrNoTarget          Error = "apply: no workload target"
	ErrNoHostTarget      Error = "apply: the plan has host units and there is no host target"
	ErrNoParentNamespace Error = "apply: a host target needs a ParentNamespace"
)

// ForeignError means an object exists that this identity did not create.
// It is left alone unless adopting.
type ForeignError struct {
	Object Ref
}

func (e *ForeignError) Error() string {
	return fmt.Sprintf("%s exists and was not created by this tool; adopt it to take it over", e.Object)
}

// CollisionError means the environment's namespace belongs to another
// environment of the same identity: two names that came out the same.
type CollisionError struct {
	Namespace string
	// Holder names the environment that has it, as its labels say.
	Holder string
}

func (e *CollisionError) Error() string {
	return fmt.Sprintf("namespace %s already belongs to environment %q", e.Namespace, e.Holder)
}

// ClusterMismatchError means the plan was made for another cluster.
type ClusterMismatchError struct {
	Plan, Cluster string
}

func (e *ClusterMismatchError) Error() string {
	return fmt.Sprintf("the plan was made for cluster %q, and this is cluster %q", e.Plan, e.Cluster)
}

// ProtectedError means the caller's Protect hook guards a namespace the
// operation would change.
type ProtectedError struct {
	Namespace string
}

func (e *ProtectedError) Error() string {
	return fmt.Sprintf("namespace %s is protected", e.Namespace)
}

// SetError means an ApplySet parent exists and cannot be used: another
// tool's, or unreadable.
type SetError struct {
	Parent Ref
	Reason string
}

func (e *SetError) Error() string {
	return fmt.Sprintf("ApplySet parent %s: %s", e.Parent, e.Reason)
}

// NotReadyError means a unit did not become ready: it failed, or its time
// ran out.
type NotReadyError struct {
	// Cause is the failure, such as a failed Job; nil when time ran out.
	Cause error
	Scope identity.Scope
	Unit  string
	// Waiting is what it was last waiting for.
	Waiting string
	// Pods are the problems its pods report, such as image pull failures.
	Pods []PodProblem
}

func (e *NotReadyError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s unit %s is not ready", e.Scope, e.Unit)
	switch {
	case e.Cause != nil:
		fmt.Fprintf(&b, ": %v", e.Cause)
	case e.Waiting != "":
		fmt.Fprintf(&b, ": %s", e.Waiting)
	}
	for _, p := range e.Pods {
		fmt.Fprintf(&b, "; %s", p)
	}
	return b.String()
}

// Unwrap returns the cause.
func (e *NotReadyError) Unwrap() error { return e.Cause }

// PodProblem is one thing a pod reports as wrong.
type PodProblem struct {
	Pod, Container, Reason, Message string
}

func (p PodProblem) String() string {
	who := "pod " + p.Pod
	if p.Container != "" {
		who += " container " + p.Container
	}
	if p.Message == "" {
		return who + ": " + p.Reason
	}
	return who + ": " + p.Reason + ": " + p.Message
}

// ScanError means a read of what exists was incomplete, so its answer
// cannot be taken as "nothing there".
type ScanError struct {
	Err error
}

func (e *ScanError) Error() string { return "incomplete read of the cluster: " + e.Err.Error() }

// Unwrap returns the cause.
func (e *ScanError) Unwrap() error { return e.Err }
