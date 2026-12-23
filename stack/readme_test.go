// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack_test

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/blairham/k8s-rigging/stack"
)

// TestReadmeExample loads the stack the README shows, so the example cannot
// drift from what the loader accepts.
func TestReadmeExample(t *testing.T) {
	data, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(data), "```yaml\n")
	if !ok {
		t.Fatal("the README has no yaml example")
	}
	doc, _, ok := strings.Cut(rest, "```")
	if !ok || !strings.Contains(doc, "kubernetes:") {
		t.Fatalf("the README's first yaml block is not a stack: %q", doc)
	}
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	if s.Services["db"].Kind != stack.StatefulSet || len(s.Secrets) != 2 {
		t.Errorf("the README's stack loaded as %+v", s)
	}
}
