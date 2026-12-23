// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package portstore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/blairham/k8s-rigging/portstore"
)

func newStore(t *testing.T, opts portstore.Options) (*portstore.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "ports.json")
	s, err := portstore.New(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func entries(t *testing.T, a portstore.Assignment) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, e := range a.Entries() {
		out[e.Service+"/"+e.Port] = e.Host
	}
	return out
}

func TestAllocateNamedAndPicked(t *testing.T) {
	s, _ := newStore(t, portstore.Options{Min: 30000, Max: 30010})
	a, err := s.Allocate(t.Context(), "demo", []portstore.Request{
		{Service: "web", Port: "http"},
		{Service: "db", Port: "pg", Want: 30000}, // named: picked ports skip it
		{Service: "api", Port: "http"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"db/pg": 30000, "api/http": 30001, "web/http": 30002}
	if got := entries(t, a); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if h, ok := a.HostPort("db", "pg"); !ok || h != 30000 {
		t.Errorf("HostPort(db, pg) = %d, %v", h, ok)
	}
}

func TestAllocateKeepsPortsAndReplacesTheSet(t *testing.T) {
	s, _ := newStore(t, portstore.Options{Min: 30000, Max: 30010})
	ctx := t.Context()
	if _, err := s.Allocate(ctx, "demo", []portstore.Request{
		{Service: "a", Port: "1"}, {Service: "b", Port: "1"}, {Service: "c", Port: "1"},
	}); err != nil {
		t.Fatal(err)
	}
	// b is dropped, d is new: a and c keep their ports, d takes b's freed one.
	a, err := s.Allocate(ctx, "demo", []portstore.Request{
		{Service: "c", Port: "1"}, {Service: "a", Port: "1"}, {Service: "d", Port: "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"a/1": 30000, "c/1": 30002, "d/1": 30001}
	if got := entries(t, a); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestEnvironmentsNeverShare(t *testing.T) {
	s, _ := newStore(t, portstore.Options{Min: 30000, Max: 30010})
	ctx := t.Context()
	if _, err := s.Allocate(ctx, "one", []portstore.Request{{Service: "web", Port: "http", Want: 30005}}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Allocate(ctx, "two", []portstore.Request{{Service: "web", Port: "http", Want: 30005}})
	var ce *portstore.ConflictError
	if !errors.As(err, &ce) || ce.Holder == nil || ce.Holder.Env != "one" {
		t.Fatalf("got %v, want a conflict held by one", err)
	}
	two, err := s.Allocate(ctx, "two", []portstore.Request{{Service: "web", Port: "http"}})
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := two.HostPort("web", "http"); h == 30005 {
		t.Fatal("a picked port took one another environment holds")
	}
}

func TestFreeIsConsulted(t *testing.T) {
	busy := map[int]bool{30000: true, 30001: true}
	s, _ := newStore(t, portstore.Options{Min: 30000, Max: 30002, Free: func(p int) bool { return !busy[p] }})
	ctx := t.Context()
	_, err := s.Allocate(ctx, "demo", []portstore.Request{{Service: "web", Port: "http", Want: 30001}})
	var ce *portstore.ConflictError
	if !errors.As(err, &ce) || ce.Holder != nil {
		t.Fatalf("got %v, want a conflict with the machine", err)
	}
	a, err := s.Allocate(ctx, "demo", []portstore.Request{{Service: "web", Port: "http"}})
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := a.HostPort("web", "http"); h != 30002 {
		t.Errorf("picked %d, want 30002", h)
	}
	// Its own port, now busy because its own forward holds it, is kept.
	busy[30002] = true
	if _, err := s.Allocate(ctx, "demo", []portstore.Request{{Service: "web", Port: "http", Want: 30002}}); err != nil {
		t.Errorf("re-asking for its own port: %v", err)
	}
	var ee *portstore.ExhaustedError
	if _, err := s.Allocate(ctx, "other", []portstore.Request{{Service: "x", Port: "1"}}); !errors.As(err, &ee) {
		t.Errorf("got %v, want *ExhaustedError", err)
	}
}

func TestBadRequests(t *testing.T) {
	s, path := newStore(t, portstore.Options{})
	ctx := t.Context()
	for _, reqs := range [][]portstore.Request{
		{{Service: "a", Port: "1"}, {Service: "a", Port: "1"}},
		{{Service: "a", Port: "1", Want: 70000}},
		{{Service: "a", Port: "1", Want: 25000}, {Service: "b", Port: "1", Want: 25000}},
	} {
		if _, err := s.Allocate(ctx, "demo", reqs); err == nil {
			t.Errorf("%v: no error", reqs)
		}
	}
	if _, err := s.Allocate(ctx, "", nil); !errors.Is(err, portstore.ErrNoEnv) {
		t.Errorf("no env: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused allocation wrote the record: %v", err)
	}
}

func TestCorruptIsNeverEmpty(t *testing.T) {
	for name, data := range map[string]string{
		"garbage":    "{not json",
		"version":    `{"version": 2, "entries": []}`,
		"duplicate":  `{"version": 1, "entries": [{"env":"a","service":"s","port":"p","host":1},{"env":"b","service":"s","port":"p","host":1}]}`,
		"incomplete": `{"version": 1, "entries": [{"env":"a","host":1}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			s, path := newStore(t, portstore.Options{})
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, aerr := s.Allocate(t.Context(), "demo", []portstore.Request{{Service: "web", Port: "http"}})
			var ce *portstore.CorruptError
			var ve *portstore.VersionError
			if !errors.As(aerr, &ce) && !errors.As(aerr, &ve) {
				t.Fatalf("got %v, want a corrupt or version error", aerr)
			}
			if _, lerr := s.Lookup(t.Context(), "demo"); lerr == nil {
				t.Error("Lookup read a corrupt record")
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != data {
				t.Errorf("the corrupt record was changed: %q, %v", got, err)
			}
		})
	}
}

func TestLookupAndRelease(t *testing.T) {
	s, path := newStore(t, portstore.Options{Min: 30000, Max: 30010})
	ctx := t.Context()
	a, err := s.Lookup(ctx, "demo")
	if err != nil || len(a.Entries()) != 0 {
		t.Fatalf("Lookup with no record = %v, %v", a.Entries(), err)
	}
	if _, serr := os.Stat(filepath.Dir(path)); !errors.Is(serr, os.ErrNotExist) {
		t.Error("Lookup created the state directory")
	}
	if _, err = s.Allocate(ctx, "demo", []portstore.Request{{Service: "web", Port: "http"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Allocate(ctx, "keep", []portstore.Request{{Service: "web", Port: "http"}}); err != nil {
		t.Fatal(err)
	}
	if err = s.Release(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	if err = s.Release(ctx, "demo"); err != nil {
		t.Errorf("releasing twice: %v", err)
	}
	gone, err := s.Lookup(ctx, "demo")
	if err != nil || len(gone.Entries()) != 0 {
		t.Errorf("after Release: %v, %v", gone.Entries(), err)
	}
	kept, err := s.Lookup(ctx, "keep")
	if err != nil || len(kept.Entries()) != 1 {
		t.Errorf("Release touched another environment: %v, %v", kept.Entries(), err)
	}
	matches, err := filepath.Glob(path + ".tmp-*")
	if err != nil || len(matches) != 0 {
		t.Errorf("temporary files left behind: %v", matches)
	}
}

// TestConcurrentAllocate runs allocations in parallel, each through its own
// Store and so its own lock descriptor, and checks no port is given twice.
func TestConcurrentAllocate(t *testing.T) {
	_, path := newStore(t, portstore.Options{})
	const n = 16
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Go(func() {
			s, err := portstore.New(path, portstore.Options{Min: 30000, Max: 30100})
			if err != nil {
				errs <- err
				return
			}
			_, err = s.Allocate(t.Context(), fmt.Sprintf("env-%d", i), []portstore.Request{
				{Service: "web", Port: "http"}, {Service: "api", Port: "http"},
			})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := portstore.New(path, portstore.Options{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int]string{}
	total := 0
	for i := range n {
		a, err := s.Lookup(t.Context(), fmt.Sprintf("env-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range a.Entries() {
			total++
			if other, dup := seen[e.Host]; dup {
				t.Errorf("port %d given to %s and %s", e.Host, other, e.Env)
			}
			seen[e.Host] = e.Env
		}
	}
	if total != 2*n {
		t.Errorf("%d entries recorded, want %d: an allocation was lost", total, 2*n)
	}
}

func TestLockHonorsCancellation(t *testing.T) {
	s, path := newStore(t, portstore.Options{})
	if _, err := s.Allocate(t.Context(), "demo", nil); err != nil {
		t.Fatal(err)
	}
	// Hold the lock from a second store, mid-call, by blocking inside Free.
	held := make(chan struct{})
	release := make(chan struct{})
	blocker, err := portstore.New(path, portstore.Options{Free: func(int) bool {
		close(held)
		<-release
		return true
	}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := blocker.Allocate(context.Background(), "blocker", []portstore.Request{{Service: "a", Port: "1"}})
		done <- err
	}()
	<-held
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Allocate(ctx, "demo", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled while the lock is held", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNew(t *testing.T) {
	if _, err := portstore.New("", portstore.Options{}); !errors.Is(err, portstore.ErrNoPath) {
		t.Errorf("no path: %v", err)
	}
	if _, err := portstore.New("x", portstore.Options{Min: 10, Max: 5}); err == nil {
		t.Error("an inverted range was accepted")
	}
}
