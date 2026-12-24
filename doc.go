// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package rigging runs a multi-service development environment on
// Kubernetes from one declarative stack file.
//
// [Engine] is the library's front door: it implements stack-spec's engine
// contract, so a stack-spec registry can run it next to other engines, and
// adds [Engine.Plan] and [Engine.List]. It reaches a cluster through an
// engine session, such as one a cluster-providers provider opens; package
// cluster adapts those.
//
// The repository is pre-release. Below the engine are identity (who the
// library acts as, and the naming contract), capability (what a cluster
// offers), stack (loading, validating and resolving a stack file),
// portstore (host ports per environment), secret (planning Secrets), render
// (the plan of objects to apply), apply (applying a plan, and tearing an
// environment down), cluster (clients and facts from a session) and inspect
// (reading environments back).
package rigging
