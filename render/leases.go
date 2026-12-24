// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	leasesGroup    = "coordination.k8s.io"
	leasesResource = "leases"
)

// leaseObjects are the ServiceAccount a service granted Leases runs as, in
// its own namespace, and the Role and RoleBinding that grant them, in the
// Leases' namespace. They come first in the unit: a pod naming a
// ServiceAccount that does not exist yet is refused.
func (s *svcRender) leaseObjects() []runtime.Object {
	l := s.svc.Settings.Leases
	if !l.Grants() {
		return nil
	}
	name := s.svc.Name + "-leases"
	sa := &corev1.ServiceAccount{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta: s.meta(s.svc.Name),
	}
	role := &rbacv1.Role{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "Role"},
		ObjectMeta: s.meta(name),
	}
	role.Namespace = s.svc.LeaseNamespace
	if len(l.Hold) > 0 {
		role.Rules = append(role.Rules,
			rbacv1.PolicyRule{
				APIGroups: []string{leasesGroup}, Resources: []string{leasesResource},
				ResourceNames: slices.Clone(l.Hold), Verbs: []string{"get", "update"},
			},
			rbacv1.PolicyRule{APIGroups: []string{leasesGroup}, Resources: []string{leasesResource}, Verbs: []string{"create"}},
		)
	}
	if l.Read {
		role.Rules = append(role.Rules, rbacv1.PolicyRule{
			APIGroups: []string{leasesGroup}, Resources: []string{leasesResource}, Verbs: []string{"get", "list", "watch"},
		})
	}
	binding := &rbacv1.RoleBinding{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "RoleBinding"},
		ObjectMeta: s.meta(name),
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: name},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: sa.Name, Namespace: sa.Namespace}},
	}
	binding.Namespace = s.svc.LeaseNamespace
	return []runtime.Object{sa, role, binding}
}
