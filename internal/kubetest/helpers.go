// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubetest

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Main runs a test binary's tests with a server started from the binaries
// in assets, handing it to set first. With assets empty the tests run
// without one (and skip what needs it), unless required, which fails the
// run instead. Call it from TestMain: the caller reads the environment.
func Main(m *testing.M, assets string, required bool, stderr io.Writer, set func(*Server)) int {
	if assets == "" {
		if required {
			return fail(stderr, "kubetest: the envtest tier is required and no binaries were given")
		}
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "kubetest-")
	if err != nil {
		return fail(stderr, err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck // best effort
	srv, err := Start(context.Background(), assets, dir)
	if err != nil {
		return fail(stderr, err)
	}
	defer srv.Stop() //nolint:errcheck // the process is ending
	set(srv)
	return m.Run()
}

// fail reports a failure to start, and returns the exit code.
func fail(w io.Writer, msg any) int {
	if _, err := fmt.Fprintln(w, msg); err != nil {
		return 2
	}
	return 1
}

// Kubeconfig returns a kubeconfig for the server whose one context is
// named name.
func (s *Server) Kubeconfig(name string) ([]byte, error) {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters[name] = &clientcmdapi.Cluster{Server: s.Config.Host, CertificateAuthorityData: s.Config.CAData}
	cfg.AuthInfos[name] = &clientcmdapi.AuthInfo{ClientCertificateData: s.Config.CertData, ClientKeyData: s.Config.KeyData}
	cfg.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name}
	cfg.CurrentContext = name
	return clientcmd.Write(*cfg)
}

// ControllerOptions say what the stand-in controller does.
type ControllerOptions struct {
	// FailJob reports Jobs to mark failed instead of complete.
	FailJob func(name string) bool
	// FinalizeNamespaces finishes deleting namespaces, as the namespace
	// controller would once their contents were gone.
	FinalizeNamespaces bool
}

func gvr(group, resource string) schema.GroupVersionResource {
	v := "v1"
	return schema.GroupVersionResource{Group: group, Version: v, Resource: resource}
}

// Controller stands in for the controllers envtest does not run, until t
// ends: it marks Deployments and StatefulSets in namespace ns (every
// namespace when empty) rolled out, and Jobs complete or failed. It is
// driven by watch events, not by time.
func Controller(tb testing.TB, dyn dynamic.Interface, ns string, opts ControllerOptions) {
	tb.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	tb.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	watchers := []schema.GroupVersionResource{
		gvr("apps", "deployments"),
		gvr("apps", "statefulsets"),
		gvr("batch", "jobs"),
	}
	if opts.FinalizeNamespaces {
		watchers = append(watchers, gvr("", "namespaces"))
	}
	for _, r := range watchers {
		ri := dyn.Resource(r)
		var w watch.Interface
		var err error
		if r.Resource == "namespaces" || ns == "" {
			w, err = ri.Watch(ctx, metav1.ListOptions{})
		} else {
			w, err = ri.Namespace(ns).Watch(ctx, metav1.ListOptions{})
		}
		if err != nil {
			tb.Fatal(err)
		}
		wg.Go(func() {
			defer w.Stop()
			for ev := range w.ResultChan() {
				o, ok := ev.Object.(*unstructured.Unstructured)
				if !ok || (ev.Type != watch.Added && ev.Type != watch.Modified) {
					continue
				}
				react(ctx, dyn, r, o, opts)
			}
		})
	}
}

func react(
	ctx context.Context,
	dyn dynamic.Interface,
	r schema.GroupVersionResource,
	o *unstructured.Unstructured,
	opts ControllerOptions,
) {
	if r.Resource == "namespaces" {
		if o.GetDeletionTimestamp() != nil {
			_ = unstructured.SetNestedSlice(o.Object, nil, "spec", "finalizers") //nolint:errcheck // a known shape
			// A failure is retried on the next event.
			if _, err := dyn.Resource(r).Update(ctx, o, metav1.UpdateOptions{}, "finalize"); err != nil {
				return
			}
		}
		return
	}
	if !status(o, opts.FailJob) {
		return
	}
	// A conflict means a newer version is on its way as another event.
	if _, err := dyn.Resource(r).Namespace(o.GetNamespace()).UpdateStatus(ctx, o, metav1.UpdateOptions{}); err != nil {
		return
	}
}

// status fills in what the controller would, and reports whether anything
// changed.
func status(o *unstructured.Unstructured, fail func(string) bool) bool {
	if o.GetKind() == "Job" {
		if st, ok := o.Object["status"].(map[string]any); ok && st["conditions"] != nil {
			return false
		}
		now := metav1.Now().UTC().Format(time.RFC3339)
		st := map[string]any{"startTime": now}
		if fail != nil && fail(o.GetName()) {
			st["failed"] = int64(1)
			st["conditions"] = []any{
				cond("FailureTarget", "BackoffLimitExceeded", now),
				cond("Failed", "BackoffLimitExceeded", now),
			}
		} else {
			st["succeeded"] = int64(1)
			st["completionTime"] = now
			st["conditions"] = []any{
				cond("SuccessCriteriaMet", "CompletionsReached", now),
				cond("Complete", "CompletionsReached", now),
			}
		}
		o.Object["status"] = st
		return true
	}
	gen := o.GetGeneration()
	og, _, _ := unstructured.NestedInt64(o.Object, "status", "observedGeneration") //nolint:errcheck // absent is zero
	n, found, _ := unstructured.NestedInt64(o.Object, "spec", "replicas")          //nolint:errcheck // absent is one
	if !found {
		n = 1
	}
	have, _, _ := unstructured.NestedInt64(o.Object, "status", "readyReplicas") //nolint:errcheck // absent is zero
	if og >= gen && have == n {
		return false
	}
	o.Object["status"] = map[string]any{
		"observedGeneration": gen, "replicas": n, "updatedReplicas": n, "readyReplicas": n,
		"availableReplicas": n, "currentReplicas": n,
	}
	return true
}

func cond(typ, reason, now string) map[string]any {
	return map[string]any{
		"type": typ, "status": "True", "reason": reason, "message": reason,
		"lastTransitionTime": now, "lastProbeTime": now,
	}
}
