// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package identity breaks every architecture rule once.
package identity

import (
	"flag"
	"fmt"
	"os"

	"example.dev/thing"
	"github.com/blairham/k8s-rigging/stack"
)

var cache = map[string]string{}

var _ = thing.X

func Bad() {
	_ = os.Getenv("HOME")
	fmt.Println(stack.Stack{}, flag.Args())
	os.Exit(1)
}
