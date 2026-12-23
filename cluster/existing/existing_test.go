// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package existing

import (
	"errors"
	"slices"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/conformance"
	"k8s.io/client-go/tools/clientcmd"
)

const twoContexts = `apiVersion: v1
kind: Config
clusters:
- {name: one, cluster: {server: "https://one.example.dev"}}
- {name: two, cluster: {server: "https://two.example.dev"}}
users:
- {name: alice, user: {token: secret-one}}
- {name: bob, user: {token: secret-two}}
contexts:
- {name: first, context: {cluster: one, user: alice}}
- {name: second, context: {cluster: two, user: bob}}
current-context: first
`

// TestNarrow: the session's kubeconfig holds the chosen context alone,
// with only its cluster and user.
func TestNarrow(t *testing.T) {
	for _, tt := range []struct{ ask, want, server, user string }{
		{ask: "", want: "first", server: "https://one.example.dev", user: "alice"},
		{ask: "second", want: "second", server: "https://two.example.dev", user: "bob"},
	} {
		name, kc, err := narrow([]byte(twoContexts), tt.ask)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := clientcmd.Load(kc)
		if err != nil {
			t.Fatal(err)
		}
		if name != tt.want || cfg.CurrentContext != tt.want || len(cfg.Contexts) != 1 || len(cfg.Clusters) != 1 ||
			len(cfg.AuthInfos) != 1 {
			t.Errorf(
				"%q: got %s with %d contexts, %d clusters, %d users",
				tt.ask,
				name,
				len(cfg.Contexts),
				len(cfg.Clusters),
				len(cfg.AuthInfos),
			)
		}
		if cfg.Clusters[cfg.Contexts[name].Cluster].Server != tt.server || cfg.AuthInfos[tt.user] == nil {
			t.Errorf("%q: the wrong cluster or user was kept: %+v", tt.ask, cfg)
		}
	}
}

func TestNarrowRefuses(t *testing.T) {
	_, _, err := narrow([]byte(twoContexts), "third")
	var ce *ContextError
	if !errors.As(err, &ce) || !slices.Equal(ce.Known, []string{"first", "second"}) {
		t.Errorf("unknown context = %v", err)
	}
	_, _, err = narrow([]byte("apiVersion: v1\nkind: Config\n"), "")
	if !errors.As(err, &ce) || ce.Context != "" {
		t.Errorf("no current context = %v", err)
	}
	if _, err := Open(t.Context(), &Options{}); !errors.Is(err, ErrNoKubeconfig) {
		t.Errorf("no kubeconfig = %v", err)
	}
}

func TestEntryConformance(t *testing.T) {
	conformance.Entry(t, backends.KindProvider, Entry())
}
