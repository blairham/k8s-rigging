// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetest

import (
	"os"
	"path/filepath"
	"testing"

	clusters "github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
)

// Session opens kc's current context through the existing cluster
// provider, as the CLI does, and closes it when t ends. The kubeconfig is
// written under t.TempDir().
func Session(t *testing.T, kc []byte) clusters.Session {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, kc, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := existing.New(existing.Options{Kubeconfig: path})
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(t.Context(), clusters.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cerr := s.Close(); cerr != nil {
			t.Errorf("closing the session: %v", cerr)
		}
	})
	return s
}
