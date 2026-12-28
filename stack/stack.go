// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package stack loads a stack for k8s-rigging: stack-spec's neutral model
// (stack.yaml, then stack.local.yaml) plus the typed kubernetes block that
// only a Kubernetes-native engine honors.
//
// It is a loader and validator, not a second language. Decoding, merging and
// validating the model are stack-spec's; this package decodes the kubernetes
// blocks strictly, checks them against the model, and refuses every other
// engine's block, so nothing in a stack is silently ignored. Every problem
// is returned at once, located where the files allow.
//
// Nothing here touches the process: the caller passes an [fs.FS] rooted at
// the project.
package stack

import (
	"time"

	spec "github.com/blairham/stack-spec/stack"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/blairham/k8s-rigging/identity"
)

// Stack is a loaded and validated stack.
type Stack struct {
	// Model is the neutral model, as stack-spec loaded it. Its engine blocks
	// are already decoded into the fields below.
	Model *spec.Stack
	// Identity is who loaded the stack: it reserves label keys and names the
	// tokens the stack may use.
	Identity identity.Identity
	// Secrets are how the secrets the stack refers to are made, keyed by
	// reference name. A reference with no entry names a Secret that must
	// already exist.
	Secrets map[string]SecretSource
	// Services hold each service's Kubernetes settings, keyed by name. Every
	// service of the model has an entry.
	Services map[string]Service
	// Extensions hold each extension's decoded settings, keyed by name: the
	// value its [ExtensionDecoder] returned, filled in.
	Extensions map[string]any
	// Isolation is how strongly the environment is kept apart.
	Isolation Isolation
	// Warnings are what still works but is deprecated, such as a field of
	// the kubernetes block that moved into stack-spec's model, sorted by
	// path. The engine reports each as a check event.
	Warnings []spec.Problem
}

// Isolation says how strongly an environment is kept apart from others. It
// names the intent; which mechanism provides it is the engine's choice.
type Isolation string

// The isolation levels.
const (
	// IsolationShared runs the environment in its own namespace of a shared
	// cluster. It is the default.
	IsolationShared Isolation = "shared"
	// IsolationDedicated gives the environment a control plane of its own,
	// such as a virtual cluster.
	IsolationDedicated Isolation = "dedicated"
)

// WorkloadKind is the controller a service runs under.
type WorkloadKind string

// The workload kinds.
const (
	// Deployment is the default.
	Deployment WorkloadKind = "Deployment"
	// StatefulSet gives each replica a stable name and its own storage.
	StatefulSet WorkloadKind = "StatefulSet"
	// Job runs to completion. Another service can wait for it with the
	// "completed" dependency condition.
	Job WorkloadKind = "Job"
)

// Strategy is how a Deployment replaces its pods when they change.
type Strategy string

// The strategies.
const (
	// RollingUpdate starts new pods before it stops old ones, so a replica
	// is always serving. It needs the old and new pods to run side by side.
	RollingUpdate Strategy = "RollingUpdate"
	// Recreate stops every old pod before it starts a new one: for a service
	// that cannot run two copies at once, such as one holding a lock or a
	// fixed consumer identity that a new pod needs before it can be ready.
	Recreate Strategy = "Recreate"
)

// Service is one service's Kubernetes settings.
type Service struct {
	// PodLabels are added to the service's pods.
	PodLabels map[string]string
	// PodAnnotations are added to the service's pods.
	PodAnnotations map[string]string
	// Storage sizes the service's named volumes. Nil means the engine's
	// default.
	Storage *Storage
	// Job tunes a Job. Nil unless Kind is [Job].
	Job *JobSettings
	// Kind is the controller. Never empty after loading.
	Kind WorkloadKind
	// NodeGroup places the service on a group of nodes the cluster offers,
	// by name. Empty means any node.
	NodeGroup string
	// Strategy is how a Deployment replaces its pods. Empty means the
	// cluster's default, a rolling update.
	Strategy Strategy
	// FSGroup is a group added to every process in the service's pod and
	// given ownership of its volumes, so an image that runs as a non-root
	// user can write its storage. Nil means none.
	FSGroup *int64
	// EphemeralStorage bounds the node-local disk the service's own
	// container uses: its writable layer, logs and emptyDir volumes. Nil
	// means no bound.
	EphemeralStorage *EphemeralStorage
	// ContainerName names the service's own container. Empty means the
	// service's name.
	ContainerName string
	// Namespace is the namespace the service lives in, a name the stack
	// chooses. Empty means the environment's own namespace. See
	// [Spec.ServiceNamespace] for the namespace it becomes on a cluster.
	Namespace string
	// Leases lets the service hold or read coordination Leases. Nil grants
	// nothing.
	Leases *Leases
	// RelaxedSecurity drops the hardening every pod gets by default: the
	// container runtime's default seccomp profile and no privilege
	// escalation. For an image that needs a setuid binary or a syscall the
	// default profile refuses.
	RelaxedSecurity bool
	// ServiceAccountToken mounts the pod's API credentials. A service that
	// holds or reads Leases gets them regardless; any other pod gets only its
	// namespace, at the path the token would have, since nothing else in it
	// talks to the API server.
	ServiceAccountToken bool
	// Annotations are set on the service's workload and its Service.
	Annotations map[string]string
	// Headless gives a Deployment's Service no virtual IP, so the service's
	// name resolves to each ready pod. A StatefulSet's always is.
	Headless bool
	// PublishNotReady routes to pods before they are ready, for members of
	// a group that must reach each other to become ready. A StatefulSet's
	// Service always does.
	PublishNotReady bool
	// PodFields sets environment variables from the pod's own fields, such
	// as POD_NAME from metadata.name, in every container of the pod. They
	// come before the rest of the environment, so a value can refer to one
	// as $(POD_NAME).
	PodFields map[string]PodField
	// Expose routes HTTP from outside the cluster to the service.
	Expose []Expose
	// Files are written into the service's containers, in the order the
	// stack lists them.
	Files []File
	// Init are containers run to completion, in order, before the
	// service's own container starts.
	Init []Container
	// Sidecars are containers that run beside the service's own container
	// in the same pod, sharing its network and volumes.
	Sidecars []Container
}

// Container is an init or sidecar container of a service's pod. It shares
// the service's volumes and mounts, and starts from the service's
// environment.
type Container struct {
	// Environment holds values set over the service's environment: a key
	// the service also sets takes this value instead.
	Environment map[string]string
	// OwnEnvironment gives the container only its own Environment and the
	// pod's fields, not the service's environment or secrets.
	OwnEnvironment bool
	// SharedStorage mounts the service's persistent volumes into a sidecar.
	// Without it a sidecar gets the service's files, secrets and scratch
	// volumes but not its claims, which only the service writes.
	SharedStorage bool
	// Name is the container's name in the pod.
	Name string
	// Image is the image it runs. Empty means the service's image.
	Image string
	// Entrypoint replaces the image's entrypoint when set.
	Entrypoint []string
	// Command replaces the image's command when set.
	Command []string
	// Ports are a sidecar's own ports. The service's Service publishes
	// them beside the service's ports. Empty for an init container.
	Ports []spec.Port
	// Readiness says when a sidecar is ready; the pod is ready only once
	// every container that has one is. Nil means the sidecar never holds
	// the pod back. Always nil for an init container.
	Readiness *spec.Readiness
	// Resources are the container's requests and limits.
	Resources *spec.Resources
	// Files are written into this container only, beside the service's
	// files, which every container of the pod gets.
	Files []File
}

// File is a file written into a service's containers from content in the
// stack: a configuration file the image reads from a fixed path. Its
// content is taken as written; tokens are not expanded in it.
type File struct {
	Mode    *int32
	Path    string
	Content string
}

// MaxFilesSize is the most content one service's files may hold together:
// they are carried in one ConfigMap, whose data the cluster caps at 1 MiB.
const MaxFilesSize = 1000 * 1000

// Storage sizes a service's named volumes.
type Storage struct {
	// Size of each volume.
	Size resource.Quantity
	// Class is the StorageClass. Empty means the cluster's default.
	Class string
}

// JobSettings tune a Job.
type JobSettings struct {
	// BackoffLimit is how many times a failed Job is retried. Nil means the
	// engine's default.
	BackoffLimit *int32
	// ActiveDeadline bounds how long the Job may run. Zero means no bound.
	ActiveDeadline time.Duration
	// TTLAfterFinished is how long a finished Job and its pods are kept
	// before the cluster deletes them. Zero means they are kept until the
	// environment is torn down. A Job deleted this way is created and run
	// again by the next bring-up, as a Job whose content changed is.
	TTLAfterFinished time.Duration
}

// Expose routes HTTP requests for Host and Path to one port of a service.
type Expose struct {
	// Port is a port's name or container port number.
	Port string
	// Host is a DNS name.
	Host string
	// Path is a URL path prefix. Never empty after loading: it defaults to
	// "/".
	Path string
}

// SecretSource says how one secret is made. Exactly one field is set.
type SecretSource struct {
	// Generate mints a random value.
	Generate *Generate
	// TLS mints a certificate and key, signed by a CA of the environment.
	TLS *TLS
	// Env takes the value from a variable the caller supplies, by name. The
	// library never reads the process environment itself.
	Env string
}

// Generate mints a random value, held under the key "value".
type Generate struct {
	// Length of the value in characters.
	Length int
}

// TLS mints a certificate, held under "tls.crt", "tls.key" and "ca.crt".
type TLS struct {
	// CommonName of the certificate. Empty means the first host.
	CommonName string
	// Hosts are the certificate's DNS names.
	Hosts []string
	// Validity is how long the certificate is valid.
	Validity time.Duration
}

// MinJobTTL is the shortest TTLAfterFinished a stack may ask for: a Job
// deleted sooner could be gone before a bring-up sees it complete.
const MinJobTTL = time.Minute

// The defaults the loader fills in.
const (
	DefaultGenerateLength = 32
	DefaultTLSValidity    = 90 * 24 * time.Hour
)

// Keys returns the keys a secret made by s holds, sorted.
func (s SecretSource) Keys() []string {
	if s.TLS != nil {
		return []string{"ca.crt", "tls.crt", "tls.key"}
	}
	return []string{"value"}
}

// PodField is a field of a running pod that an environment variable can
// carry.
type PodField string

// The pod fields an environment variable can carry.
const (
	PodName           PodField = "metadata.name"
	PodNamespace      PodField = "metadata.namespace"
	PodUID            PodField = "metadata.uid"
	PodNodeName       PodField = "spec.nodeName"
	PodServiceAccount PodField = "spec.serviceAccountName"
	PodIP             PodField = "status.podIP"
	PodHostIP         PodField = "status.hostIP"
)

// PodFieldNames lists every field a PodFields entry may name.
func PodFieldNames() []PodField {
	return []PodField{PodName, PodNamespace, PodUID, PodNodeName, PodServiceAccount, PodIP, PodHostIP}
}

// Leases lets a service hold or read coordination Leases, for leader
// election or a claim another service checks. A service that is granted
// anything runs as a ServiceAccount of its own, named after it, bound to a
// Role named "<service>-leases".
type Leases struct {
	// Namespace is the namespace the Leases live in, placed as a service's
	// namespace is. Empty means the service's own.
	Namespace string
	// Hold names the Leases the service may take and renew: get and update
	// on those names, and create on Leases, which cannot be limited to a
	// name because a Lease has none until it exists.
	Hold []string
	// Read lets the service get, list and watch every Lease in Namespace.
	Read bool
}

// Grants reports whether l grants anything.
func (l *Leases) Grants() bool { return l != nil && (len(l.Hold) > 0 || l.Read) }

// EphemeralStorage is a request and a limit of node-local disk. Either may be
// empty.
type EphemeralStorage struct {
	Request resource.Quantity
	Limit   resource.Quantity
}
