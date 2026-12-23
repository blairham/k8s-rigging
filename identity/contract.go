// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package identity

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"strings"
)

// ContractVersion is the version of the naming contract: every name this
// file derives. It changes whenever any derived name does.
const ContractVersion = "1"

// The well-known label keys the contract uses besides the identity's own.
const (
	// ManagedByLabel carries [Identity.Name] on every object.
	ManagedByLabel = "app.kubernetes.io/managed-by"
	// PartOfLabel carries [Identity.PartOf] when it is set.
	PartOfLabel = "app.kubernetes.io/part-of"
	// ApplySetPartOfLabel marks an object as a member of an ApplySet
	// (KEP-3659). Its value is [Identity.ApplySetID].
	ApplySetPartOfLabel = "applyset.kubernetes.io/part-of"
	// ApplySetIDLabel marks an ApplySet parent.
	ApplySetIDLabel = "applyset.kubernetes.io/id"
	// ApplySetToolingAnnotation names the tool that manages an ApplySet.
	ApplySetToolingAnnotation = "applyset.kubernetes.io/tooling"
)

// Env names one environment: a running copy of a stack. Owner tells apart
// environments of the same name by different people sharing a cluster.
type Env struct {
	Name  string
	Owner string
}

// Scope is where an environment's objects live: in its own cluster, or on
// the host cluster under it when the environment runs layered.
type Scope string

// The scopes.
const (
	ScopeWorkload Scope = "workload"
	ScopeHost     Scope = "host"
)

// FieldManager is the server-side apply field manager.
func (id Identity) FieldManager() string { return id.Name }

// EnvironmentLabel holds the environment's name on every object.
func (id Identity) EnvironmentLabel() string { return id.key("environment") }

// OwnerLabel holds the environment's owner, when it has one.
func (id Identity) OwnerLabel() string { return id.key("owner") }

// ServiceLabel holds the service an object belongs to. It is the only
// selector label: ownership labels never go in an immutable selector.
func (id Identity) ServiceLabel() string { return id.key("service") }

// LevelLabel holds the dependency level a service's objects are applied at,
// so a stopped environment can be started again in order without its stack.
func (id Identity) LevelLabel() string { return id.key("level") }

// ContentHashAnnotation holds the hash of what a workload mounts, so a pod
// rolls exactly when that changes.
func (id Identity) ContentHashAnnotation() string { return id.key("content-hash") }

// OwnedNamespaceAnnotation marks a namespace k8s-rigging created, and may
// therefore delete.
func (id Identity) OwnedNamespaceAnnotation() string { return id.key("owned") }

func (id Identity) key(suffix string) string { return id.Domain + "/" + suffix }

// Labels returns the labels every object of env carries.
func (id Identity) Labels(env Env) map[string]string {
	l := map[string]string{
		ManagedByLabel:        id.Name,
		id.EnvironmentLabel(): labelValue(env.Name),
	}
	if o := labelValue(env.Owner); o != "" {
		l[id.OwnerLabel()] = o
	}
	if id.PartOf != "" {
		l[PartOfLabel] = id.PartOf
	}
	return l
}

// SelectorLabels returns the immutable selector of a service's workload.
func (id Identity) SelectorLabels(service string) map[string]string {
	return map[string]string{id.ServiceLabel(): service}
}

// maxOwnerLength caps the owner's share of a namespace name.
const maxOwnerLength = 20

// Namespace returns the namespace of env: "<name>-<env>" or
// "<name>-<env>-<owner>", lowercased, with anything outside [a-z0-9-] turned
// into '-'. The owner is cut to 20 characters. When the whole is longer than
// 63, the environment's part is cut and followed by a hash of the uncut
// environment and owner, so the owner always survives and two long names
// stay apart. It returns an [*EnvError] when env's name has no letter or
// digit, and an [*Error] when id does not validate.
func (id Identity) Namespace(env Env) (string, error) {
	if err := id.Validate(); err != nil {
		return "", err
	}
	name := sanitize(env.Name)
	if name == "" {
		return "", &EnvError{Env: env}
	}
	owner := sanitize(env.Owner)
	if len(owner) > maxOwnerLength {
		owner = strings.TrimRight(owner[:maxOwnerLength], "-")
	}
	suffix := ""
	if owner != "" {
		suffix = "-" + owner
	}
	ns := id.Name + "-" + name + suffix
	if len(ns) <= 63 {
		return ns, nil
	}
	h := "-" + Hash([]byte(env.Name), []byte(env.Owner))[:6]
	room := 63 - len(id.Name) - 1 - len(h) - len(suffix)
	cut := strings.TrimRight(name[:room], "-")
	return id.Name + "-" + cut + h + suffix, nil
}

// EnvError means an environment's name cannot form a namespace.
type EnvError struct {
	Env Env
}

func (e *EnvError) Error() string {
	return "identity: environment name " + strconv.Quote(e.Env.Name) + " has no letter or digit"
}

// ContextName returns the kube context name of env: "<name>/<env>" or
// "<name>/<owner>/<env>".
func (id Identity) ContextName(env Env) string {
	if o := sanitize(env.Owner); o != "" {
		return id.Name + "/" + o + "/" + sanitize(env.Name)
	}
	return id.Name + "/" + sanitize(env.Name)
}

// CASecretName is the Secret holding the certificate authority that signs
// an environment's generated TLS certificates, in its namespace.
func (id Identity) CASecretName() string { return id.Name + "-ca" }

// ApplySetParentName returns the name of the Secret that is the ApplySet
// parent of a scope. A workload scope's parent lives in the environment's
// namespace; a host scope's lives on the host, so it outlives the layered
// cluster.
func (id Identity) ApplySetParentName(scope Scope) string {
	if scope == ScopeHost {
		return id.Name + "-applyset-host"
	}
	return id.Name + "-applyset"
}

// ApplySetID returns the ApplySet ID of a parent Secret, as KEP-3659 defines
// it: "applyset-" + base64url(sha256("<name>.<namespace>.Secret.")) + "-v1".
func (id Identity) ApplySetID(parentName, namespace string) string {
	sum := sha256.Sum256([]byte(parentName + "." + namespace + ".Secret."))
	return "applyset-" + base64.RawURLEncoding.EncodeToString(sum[:]) + "-v1"
}

// ApplySetTooling returns the ApplySet tooling annotation value.
func (id Identity) ApplySetTooling() string {
	return id.Name + "/v" + ContractVersion
}

// Hash returns the content hash the contract uses everywhere: the first 16
// hex digits of a SHA-256 over the parts, each prefixed by its length so no
// two lists of parts collide.
func Hash(parts ...[]byte) string {
	h := sha256.New()
	var n [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// labelValue is s sanitized, and when that is longer than a label value may
// be, cut to 56 and followed by '-' and a hash of s.
func labelValue(s string) string {
	v := sanitize(s)
	if len(v) <= 63 {
		return v
	}
	return strings.TrimRight(v[:56], "-") + "-" + Hash([]byte(s))[:6]
}

// sanitize lowercases s, turns every run of characters outside [a-z0-9]
// into one '-', and trims '-' from both ends.
func sanitize(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			continue
		}
		dash = true
	}
	return b.String()
}
