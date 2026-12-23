// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command k8s-rigging runs a multi-service development environment on
// Kubernetes from one stack file. See package command.
package main

import (
	"os"

	"github.com/blairham/k8s-rigging/command"
)

// version is stamped by the release build (-ldflags -X main.version=...).
// Empty means the module's version from the build information.
var version string

func main() { os.Exit(command.Run(version, os.Args[1:])) }
