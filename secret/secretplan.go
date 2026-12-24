// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package secret

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/blairham/k8s-rigging/identity"
)

// Set is every Secret an environment needs, decided. It holds
// values, and never shows them: see the package documentation.
type Set struct {
	namespace string
	entries   []entry
}

type entry struct {
	data        map[string][]byte
	name        string
	kind        Kind
	action      Action
	secretType  corev1.SecretType
	fingerprint string
	keys        []string // for external entries, whose data is not kept
	namespaces  []string // where it is written, or for an external entry where it was found
	consumers   []string
	external    bool
}

// Info describes one planned Secret, without its data.
type Info struct {
	Name   string `json:"name"`
	Kind   Kind   `json:"kind"`
	Action Action `json:"action"`
	// Fingerprint changes exactly when the data does: a salted hash, never
	// the value.
	Fingerprint string   `json:"fingerprint"`
	Keys        []string `json:"keys"`
	// Consumers are the services that use it, sorted.
	Consumers []string `json:"consumers,omitempty"`
	// Namespaces are where it lives, sorted, when that is anywhere but the
	// environment's own namespace alone.
	Namespaces []string `json:"namespaces,omitempty"`
}

func (e entry) info(home string) Info {
	keys := e.keys
	if !e.external {
		keys = slices.Sorted(maps.Keys(e.data))
	}
	in := Info{
		Name: e.name, Kind: e.kind, Action: e.action, Fingerprint: e.fingerprint,
		Keys: slices.Clone(keys), Consumers: slices.Clone(e.consumers),
	}
	if !slices.Equal(e.namespaces, []string{home}) {
		in.Namespaces = slices.Clone(e.namespaces)
	}
	return in
}

// Namespace is where the Secrets live.
func (p *Set) Namespace() string { return p.namespace }

// Infos returns every planned Secret, sorted by name.
func (p *Set) Infos() []Info {
	out := make([]Info, 0, len(p.entries))
	for _, e := range p.entries {
		out = append(out, e.info(p.namespace))
	}
	return out
}

// Get returns the named Secret's info.
func (p *Set) Get(name string) (Info, bool) {
	i := slices.IndexFunc(p.entries, func(e entry) bool { return e.name == name })
	if i < 0 {
		return Info{}, false
	}
	return p.entries[i].info(p.namespace), true
}

// Objects returns the Secrets to apply, labeled for id and env, in name
// order, one for each namespace a Secret lives in. External Secrets are not among them. Each is a fresh copy: these
// are the only values that hold data, and they are for applying, never for
// showing.
func (p *Set) Objects(id identity.Identity, env identity.Env) []*corev1.Secret {
	out := make([]*corev1.Secret, 0, len(p.entries))
	for _, e := range p.entries {
		if e.external {
			continue
		}
		homes := e.namespaces
		if len(homes) == 0 {
			homes = []string{p.namespace}
		}
		for _, ns := range homes {
			data := make(map[string][]byte, len(e.data))
			for k, v := range e.data {
				data[k] = slices.Clone(v)
			}
			out = append(out, &corev1.Secret{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
				ObjectMeta: metav1.ObjectMeta{
					Name: e.name, Namespace: ns, Labels: id.Labels(env),
					Annotations: map[string]string{id.ContentHashAnnotation(): e.fingerprint},
				},
				Type: e.secretType,
				Data: data,
			})
		}
	}
	return out
}

// String lists each Secret as "name kind action fingerprint", one a line.
func (p *Set) String() string {
	var b strings.Builder
	for _, e := range p.entries {
		fmt.Fprintf(&b, "%s %s %s %s\n", e.name, e.kind, e.action, e.fingerprint)
	}
	return b.String()
}

// GoString is String, so %#v never prints values either.
func (p *Set) GoString() string { return p.String() }

// MarshalJSON writes the namespace and each Secret's [Info].
func (p *Set) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Namespace string `json:"namespace"`
		Secrets   []Info `json:"secrets"`
	}{p.namespace, p.Infos()})
}
