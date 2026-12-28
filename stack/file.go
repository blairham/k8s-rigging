// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import "go.yaml.in/yaml/v3"

// The kubernetes block as written. stack-spec's Block.Decode reads these
// strictly: a key none of them defines is a located problem. They are turned
// into the public, typed values by validation, never handed out.

// fileStack is the stack-level kubernetes block.
type fileStack struct {
	Extensions map[string]rawNode    `yaml:"extensions"`
	Secrets    map[string]fileSecret `yaml:"secrets"`
	Isolation  at[string]            `yaml:"isolation"`
}

type fileSecret struct {
	Generate *fileGenerate `yaml:"generate"`
	TLS      *fileTLS      `yaml:"tls"`
	Env      at[string]    `yaml:"env"`
}

type fileGenerate struct {
	Length at[int] `yaml:"length"`
}

type fileTLS struct {
	Hosts      []at[string] `yaml:"hosts"`
	CommonName at[string]   `yaml:"commonName"`
	Validity   at[string]   `yaml:"validity"`
}

// fileService is a service's kubernetes block.
type fileService struct {
	PodLabels       map[string]at[string] `yaml:"podLabels"`
	PodAnnotations  map[string]at[string] `yaml:"podAnnotations"`
	Storage         *fileStorage          `yaml:"storage"`
	Job             *fileJob              `yaml:"job"`
	Expose          []fileExpose          `yaml:"expose"`
	Kind            at[string]            `yaml:"kind"`
	NodeGroup       at[string]            `yaml:"nodeGroup"`
	Strategy        at[string]            `yaml:"strategy"`
	FSGroup         at[int64]             `yaml:"fsGroup"`
	Ephemeral       *fileEphemeral        `yaml:"ephemeralStorage"`
	PodFields       map[string]at[string] `yaml:"podFields"`
	ContainerName   at[string]            `yaml:"containerName"`
	Namespace       at[string]            `yaml:"namespace"`
	Leases          *fileLeases           `yaml:"leases"`
	RelaxedSecurity at[bool]              `yaml:"relaxedSecurity"`
	APIToken        at[bool]              `yaml:"serviceAccountToken"`
	Annotations     map[string]at[string] `yaml:"annotations"`
	Headless        at[bool]              `yaml:"headless"`
	PublishNotReady at[bool]              `yaml:"publishNotReady"`
	// Files, Init, Sidecars and FSGroup are deprecated here: they are
	// fields of stack-spec's model, which adoptModel copies in.
	Files    []fileFile      `yaml:"files"`
	Init     []fileContainer `yaml:"init"`
	Sidecars []fileContainer `yaml:"sidecars"`
	// SharedStorage names the model's sidecars that mount the service's
	// persistent volumes.
	SharedStorage []at[string] `yaml:"sharedStorage"`
	// paths are the model paths of the fields adoptModel copied in.
	paths map[string]string
}

type fileContainer struct {
	Environment map[string]at[string] `yaml:"environment"`
	Files       []fileFile            `yaml:"files"`
	Readiness   *fileReadiness        `yaml:"readiness"`
	Resources   *fileResources        `yaml:"resources"`
	Ports       []filePort            `yaml:"ports"`
	Entrypoint  []string              `yaml:"entrypoint"`
	Command     []string              `yaml:"command"`
	Name        at[string]            `yaml:"name"`
	Image       at[string]            `yaml:"image"`
	Inherit     at[bool]              `yaml:"inheritEnvironment"`
	Shared      at[bool]              `yaml:"sharedStorage"`
}

type filePort struct {
	Name      at[string] `yaml:"name"`
	Container at[int]    `yaml:"container"`
}

type fileReadiness struct {
	HTTP        *fileHTTPProbe `yaml:"http"`
	TCP         *fileTCPProbe  `yaml:"tcp"`
	Exec        []string       `yaml:"exec"`
	Interval    at[string]     `yaml:"interval"`
	Timeout     at[string]     `yaml:"timeout"`
	StartPeriod at[string]     `yaml:"startPeriod"`
	Retries     at[int]        `yaml:"retries"`
}

type fileHTTPProbe struct {
	Port at[string] `yaml:"port"`
	Path at[string] `yaml:"path"`
}

type fileTCPProbe struct {
	Port at[string] `yaml:"port"`
}

type fileResources struct {
	CPURequest    at[string] `yaml:"cpuRequest"`
	CPULimit      at[string] `yaml:"cpuLimit"`
	MemoryRequest at[string] `yaml:"memoryRequest"`
	MemoryLimit   at[string] `yaml:"memoryLimit"`
}

type fileFile struct {
	Path    at[string] `yaml:"path"`
	Content at[string] `yaml:"content"`
	Mode    at[int]    `yaml:"mode"`
}

type fileStorage struct {
	Size  at[string] `yaml:"size"`
	Class at[string] `yaml:"class"`
}

type fileJob struct {
	ActiveDeadline   at[string] `yaml:"activeDeadline"`
	BackoffLimit     at[int]    `yaml:"backoffLimit"`
	TTLAfterFinished at[string] `yaml:"ttlAfterFinished"`
}

type fileExpose struct {
	Port at[string] `yaml:"port"`
	Host at[string] `yaml:"host"`
	Path at[string] `yaml:"path"`
}

// at is a scalar together with where it was written, so a problem with its
// value is located at the value, not at the start of the block.
type at[T any] struct {
	V      T
	Line   int
	Column int
	Set    bool
}

// UnmarshalYAML records the position, then decodes the scalar. A value of
// the wrong kind comes back as the library's located type error.
func (a *at[T]) UnmarshalYAML(n *yaml.Node) error {
	a.Line, a.Column, a.Set = n.Line, n.Column, true
	return n.Decode(&a.V)
}

type fileLeases struct {
	Hold      []at[string] `yaml:"hold"`
	Namespace at[string]   `yaml:"namespace"`
	Read      at[bool]     `yaml:"read"`
}

type fileEphemeral struct {
	Request at[string] `yaml:"request"`
	Limit   at[string] `yaml:"limit"`
}
