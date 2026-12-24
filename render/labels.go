// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package render

// nameLabel is the label Kubernetes recommends for an application's name.
const nameLabel = "app.kubernetes.io/name"

// instanceLabel is the label Kubernetes recommends for the instance of an
// application: the environment, since one stack runs in many.
const instanceLabel = "app.kubernetes.io/instance"
