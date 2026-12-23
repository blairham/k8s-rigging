// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	spec "github.com/blairham/stack-spec/stack"

	"github.com/blairham/k8s-rigging/stack"
)

type routeSettings struct {
	Gateway struct {
		Name string `yaml:"name"`
	} `yaml:"gateway"`
	Zone string `yaml:"zone"`
}

type routes struct{}

func (routes) NewSettings() any { return &routeSettings{} }

func loadExt(t *testing.T, ext string) (*stack.Stack, []string) {
	t.Helper()
	doc := "name: shop\nservices:\n  web:\n    image: web\nkubernetes:\n  extensions:\n" + ext
	s, err := stack.Load(t.Context(), stack.LoadOptions{
		Root:       fstest.MapFS{"stack.yaml": {Data: []byte(doc)}},
		Extensions: map[string]stack.ExtensionDecoder{"routes": routes{}},
	})
	if err == nil {
		return s, nil
	}
	var ve *spec.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("got %v, want a *spec.ValidationError", err)
	}
	var out []string
	for _, p := range ve.Problems {
		out = append(out, strings.TrimPrefix(p.String(), "stack.yaml:"))
	}
	return nil, out
}

func TestExtensions(t *testing.T) {
	s, probs := loadExt(t, "    routes:\n      zone: a\n      gateway: {name: edge}\n")
	if probs != nil {
		t.Fatal(probs)
	}
	got, ok := s.Extensions["routes"].(*routeSettings)
	if !ok || got.Zone != "a" || got.Gateway.Name != "edge" {
		t.Errorf("settings = %#v", s.Extensions["routes"])
	}

	// Configured with no settings: the zero value, still present.
	if s, _ = loadExt(t, "    routes:\n"); s == nil || !reflect.DeepEqual(s.Extensions["routes"], &routeSettings{}) {
		t.Errorf("empty settings = %#v", s)
	}

	for _, tt := range []struct{ ext, want string }{
		{"    other: {}\n", `7:12: kubernetes.extensions.other: unknown extension "other"; the registered ones are routes`},
		{"    routes:\n      zone: a\n      gateway: {port: 80}\n", "9:17: kubernetes.extensions.routes.gateway.port: "},
		{"    routes:\n      zones: a\n", "8:7: kubernetes.extensions.routes.zones: "},
	} {
		_, probs := loadExt(t, tt.ext)
		if len(probs) != 1 || !strings.HasPrefix(probs[0], tt.want) {
			t.Errorf("%q: got %q, want one problem starting %q", tt.ext, probs, tt.want)
		}
	}
}
