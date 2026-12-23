// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package identity names everything k8s-rigging creates.
//
// An [Identity] is a value: the library has no global one. A tool that
// embeds the library passes its own, and every derived name (label and
// annotation keys, namespaces, kube contexts, the server-side apply field
// manager, ApplySet parents) follows from it through the naming contract in
// this package.
//
// The naming contract is versioned ([ContractVersion]). Changing any derived
// name changes the contract, and is a breaking change: objects in a running
// environment would no longer be recognized, and selectors are immutable.
package identity

import (
	"fmt"
	"strings"
)

// Identity is who k8s-rigging acts as.
type Identity struct {
	// Name is the field manager, the managed-by label value, the prefix of
	// environment namespaces ("<name>-") and of kube contexts ("<name>/").
	Name string
	// Domain prefixes every label and annotation key, and names the API
	// group.
	Domain string
	// PartOf, when set, is the app.kubernetes.io/part-of value on every
	// object. Optional.
	PartOf string
}

// Default returns the identity k8s-rigging uses when a caller gives none.
func Default() Identity {
	return Identity{Name: "rigging", Domain: "rigging.io"}
}

// MaxNameLength is the longest [Identity.Name]: it prefixes namespaces,
// which are DNS labels of at most 63 characters, so it leaves room for the
// environment and its owner.
const MaxNameLength = 20

// Validate reports every way id cannot be used, or nil.
func (id Identity) Validate() error {
	var problems []string
	switch {
	case id.Name == "":
		problems = append(problems, "the name is empty")
	case len(id.Name) > MaxNameLength || !isDNSLabel(id.Name):
		problems = append(problems, fmt.Sprintf(
			"name %q must be lowercase letters, digits and '-', at most %d, starting with a letter and ending with a letter or digit",
			id.Name,
			MaxNameLength,
		))
	case id.Name[0] < 'a' || id.Name[0] > 'z':
		problems = append(problems, fmt.Sprintf("name %q must start with a letter", id.Name))
	}
	if id.Domain == "" {
		problems = append(problems, "the domain is empty")
	} else if !isDNSSubdomain(id.Domain) || !strings.Contains(id.Domain, ".") {
		problems = append(problems, fmt.Sprintf(
			"domain %q must be a DNS name with at least one dot, such as \"example.dev\"", id.Domain,
		))
	}
	if id.PartOf != "" && !isLabelValue(id.PartOf) {
		problems = append(problems, fmt.Sprintf("part-of %q is not a valid label value", id.PartOf))
	}
	if len(problems) == 0 {
		return nil
	}
	return &Error{Problems: problems}
}

// Error lists every problem [Identity.Validate] found.
type Error struct {
	Problems []string
}

// Error joins the problems.
func (e *Error) Error() string {
	return "identity: " + strings.Join(e.Problems, "; ")
}

// isDNSLabel reports whether s is an RFC 1123 label: at most 63 lowercase
// letters, digits and '-', starting and ending with a letter or digit.
func isDNSLabel(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case isLowerAlnum(c):
		case c == '-' && i > 0 && i < len(s)-1:
		default:
			return false
		}
	}
	return true
}

// isDNSSubdomain reports whether s is an RFC 1123 subdomain: dot-separated
// labels, at most 253 in all.
func isDNSSubdomain(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if !isDNSLabel(label) {
			return false
		}
	}
	return true
}

// isLabelValue reports whether s is a Kubernetes label value: empty, or at
// most 63 alphanumerics, '-', '_' and '.', starting and ending with an
// alphanumeric.
func isLabelValue(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 63 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		alnum := isLowerAlnum(c) || (c >= 'A' && c <= 'Z')
		switch {
		case alnum:
		case (c == '-' || c == '_' || c == '.') && i > 0 && i < len(s)-1:
		default:
			return false
		}
	}
	return true
}

func isLowerAlnum(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') }
