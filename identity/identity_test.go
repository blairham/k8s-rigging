// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package identity_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/blairham/k8s-rigging/identity"
)

func TestDefaultIsValid(t *testing.T) {
	if err := identity.Default().Validate(); err != nil {
		t.Fatal(err)
	}
	if identity.Default() != (identity.Identity{Name: "rigging", Domain: "rigging.io"}) {
		t.Fatalf("Default() = %+v", identity.Default())
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		id   identity.Identity
		want []string // substrings of each problem, in order
	}{
		{identity.Identity{Name: "acme", Domain: "example.dev", PartOf: "platform"}, nil},
		{identity.Identity{}, []string{"name is empty", "domain is empty"}},
		{identity.Identity{Name: "Acme", Domain: "example.dev"}, []string{`name "Acme"`}},
		{identity.Identity{Name: "9lives", Domain: "example.dev"}, []string{"must start with a letter"}},
		{identity.Identity{Name: strings.Repeat("a", 21), Domain: "example.dev"}, []string{"at most 20"}},
		{identity.Identity{Name: "acme", Domain: "localhost"}, []string{"at least one dot"}},
		{identity.Identity{Name: "acme", Domain: "Example.dev"}, []string{`domain "Example.dev"`}},
		{identity.Identity{Name: "acme", Domain: "example.dev", PartOf: "-x"}, []string{"part-of"}},
	}
	for _, tt := range tests {
		err := tt.id.Validate()
		if tt.want == nil {
			if err != nil {
				t.Errorf("%+v: %v", tt.id, err)
			}
			continue
		}
		var e *identity.Error
		if !errors.As(err, &e) {
			t.Errorf("%+v: got %v, want an *identity.Error", tt.id, err)
			continue
		}
		if len(e.Problems) != len(tt.want) {
			t.Errorf("%+v: got %q, want %d problems", tt.id, e.Problems, len(tt.want))
			continue
		}
		for i, w := range tt.want {
			if !strings.Contains(e.Problems[i], w) {
				t.Errorf("%+v: problem %d = %q, want it to contain %q", tt.id, i, e.Problems[i], w)
			}
		}
	}
}
