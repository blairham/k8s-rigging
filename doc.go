// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package rigging runs a multi-service development environment on
// Kubernetes from one declarative stack file. The repository is pre-release:
// its packages so far are identity (who the library acts as, and the naming
// contract), capability (what a cluster offers), stack (loading, validating
// and resolving a stack file), portstore (host ports per environment),
// secret (planning Secrets), render (the plan of objects to apply) and
// apply (applying a plan, and tearing an environment down).
package rigging
