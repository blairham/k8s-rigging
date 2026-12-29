// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
)

// follower keeps what a list selector matches, from a watch that starts at
// a known resourceVersion: the one a server returned with an object, or the
// one of a list. When that version has expired (410 Gone) it lists again
// and watches from the listed version. A watch the server ends is resumed
// from the last version seen.
type follower struct {
	ri    dynamic.ResourceInterface
	w     watch.Interface
	items map[string]*unstructured.Unstructured // by name
	sel   metav1.ListOptions
	// name, when set, is the only object kept, whatever else the server
	// sends.
	name string
	rv   string
}

func newFollower(ri dynamic.ResourceInterface, sel metav1.ListOptions, name string) *follower {
	return &follower{ri: ri, sel: sel, name: name, items: map[string]*unstructured.Unstructured{}}
}

// seed starts from o, as a server returned it.
func (f *follower) seed(o *unstructured.Unstructured) {
	f.items = map[string]*unstructured.Unstructured{o.GetName(): o}
	f.rv = o.GetResourceVersion()
}

// list replaces what f keeps with what the selector matches now.
func (f *follower) list(ctx context.Context) error {
	l, err := f.ri.List(ctx, f.sel)
	if err != nil {
		return err
	}
	f.items = make(map[string]*unstructured.Unstructured, len(l.Items))
	for i := range l.Items {
		if o := &l.Items[i]; f.name == "" || o.GetName() == f.name {
			f.items[o.GetName()] = o
		}
	}
	f.rv = l.GetResourceVersion()
	return nil
}

// start opens the watch at the last version seen, listing again first when
// that version has expired.
func (f *follower) start(ctx context.Context) error {
	f.stop()
	w, err := f.watch(ctx)
	if expired(err) {
		if lerr := f.list(ctx); lerr != nil {
			return lerr
		}
		w, err = f.watch(ctx)
	}
	if err != nil {
		return err
	}
	f.w = w
	return nil
}

func (f *follower) watch(ctx context.Context) (watch.Interface, error) {
	opts := f.sel
	opts.ResourceVersion = f.rv
	opts.AllowWatchBookmarks = true
	return f.ri.Watch(ctx, opts)
}

// events is the open watch's channel; nil, which never delivers, when there
// is none.
func (f *follower) events() <-chan watch.Event {
	if f == nil || f.w == nil {
		return nil
	}
	return f.w.ResultChan()
}

// handle applies one event from events, or the end of the watch when ok is
// false.
func (f *follower) handle(ctx context.Context, ev watch.Event, ok bool) error {
	if !ok {
		return f.start(ctx)
	}
	switch ev.Type {
	case watch.Error:
		err := apierrors.FromObject(ev.Object)
		if !expired(err) {
			return err
		}
		f.stop()
		if err := f.list(ctx); err != nil {
			return err
		}
		return f.start(ctx)
	case watch.Bookmark:
		if m, err := meta.Accessor(ev.Object); err == nil {
			f.rv = m.GetResourceVersion()
		}
	case watch.Added, watch.Modified, watch.Deleted:
		o, isObject := ev.Object.(*unstructured.Unstructured)
		if !isObject {
			return nil
		}
		f.rv = o.GetResourceVersion()
		switch {
		case f.name != "" && o.GetName() != f.name:
		case ev.Type == watch.Deleted:
			delete(f.items, o.GetName())
		default:
			f.items[o.GetName()] = o
		}
	}
	return nil
}

// stop closes the watch, if one is open.
func (f *follower) stop() {
	if f != nil && f.w != nil {
		f.w.Stop()
		f.w = nil
	}
}

// expired reports a resourceVersion too old to watch from: 410 Gone.
func expired(err error) bool {
	return apierrors.IsResourceExpired(err) || apierrors.IsGone(err)
}
