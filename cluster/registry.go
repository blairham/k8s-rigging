// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"fmt"

	"go.yaml.in/yaml/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/k8s-rigging/capability"
)

// The ConfigMap a cluster with a local registry publishes it in, by
// KEP-1755 ("Communicating a local registry"), and its key.
const (
	LocalRegistryNamespace = "kube-public"
	LocalRegistryConfigMap = "local-registry-hosting"
	LocalRegistryKey       = "localRegistryHosting.v1"
)

// LocalRegistry reads the cluster's local registry from its KEP-1755
// ConfigMap: Push is where the developer's machine pushes ("host"), and
// Pull where the nodes pull ("hostFromContainerRuntime", else the same).
// A cluster that publishes none gives nil.
func LocalRegistry(ctx context.Context, kube kubernetes.Interface) (*capability.Registry, error) {
	cm, err := kube.CoreV1().ConfigMaps(LocalRegistryNamespace).Get(ctx, LocalRegistryConfigMap, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
		return nil, nil //nolint:nilnil // none published, or none this caller may read
	case err != nil:
		return nil, fmt.Errorf("cluster: reading %s/%s: %w", LocalRegistryNamespace, LocalRegistryConfigMap, err)
	}
	raw, ok := cm.Data[LocalRegistryKey]
	if !ok {
		return nil, nil //nolint:nilnil // a ConfigMap of another version only
	}
	var v struct {
		Host                     string `yaml:"host"`
		HostFromContainerRuntime string `yaml:"hostFromContainerRuntime"`
	}
	if err := yaml.Unmarshal([]byte(raw), &v); err != nil {
		return nil, fmt.Errorf("cluster: %s/%s %s: %w", LocalRegistryNamespace, LocalRegistryConfigMap, LocalRegistryKey, err)
	}
	if v.Host == "" {
		return nil, nil //nolint:nilnil // no host to push to from outside
	}
	return &capability.Registry{Push: v.Host, Pull: v.HostFromContainerRuntime}, nil
}
