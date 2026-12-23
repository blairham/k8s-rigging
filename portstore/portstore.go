// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package portstore keeps the per-machine record of which host ports each
// environment uses, so environments side by side never take the same port
// and an environment keeps its ports from one run to the next.
//
// The record is one JSON file at a path the caller chooses. Every change
// happens under an exclusive lock on a sibling ".lock" file, and is written
// to a temporary file, synced and renamed into place, so a crash leaves the
// old record or the new one, never half of either. A record that cannot be
// read is an error, never treated as empty: an empty record would hand out
// ports that are in use.
package portstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Version is the record format this package reads and writes.
const Version = 1

// The default range ports are picked from when a request names none.
const (
	DefaultMin = 20000
	DefaultMax = 29999
)

// Options tune a Store.
type Options struct {
	// Free reports whether a port is free on this machine, for a port the
	// record does not already give to the same environment. Nil means only
	// the record decides.
	Free func(port int) bool
	// Min and Max bound the ports picked for requests that name none. Zero
	// means DefaultMin and DefaultMax.
	Min, Max int
}

// Store is the record at one path. It holds no state between calls: every
// call reads the file under the lock.
type Store struct {
	free     func(int) bool
	path     string
	min, max int
}

// New returns a Store for the record at path. It does not touch the file.
func New(path string, opts Options) (*Store, error) {
	if path == "" {
		return nil, ErrNoPath
	}
	s := &Store{path: path, free: opts.Free, min: cmp.Or(opts.Min, DefaultMin), max: cmp.Or(opts.Max, DefaultMax)}
	if s.min < 1 || s.max > 65535 || s.min > s.max {
		return nil, fmt.Errorf("portstore: range %d-%d is not within 1-65535", s.min, s.max)
	}
	return s, nil
}

// Request asks for a host port for one port of one service.
type Request struct {
	// Service and Port name the port; Port is a name or number, as the
	// caller keys it.
	Service string
	Port    string
	// Want is the host port asked for. Zero means any: the port the
	// environment had before when it is still free, else the lowest free
	// one in range.
	Want int
}

// Entry is one host port given to one port of an environment.
type Entry struct {
	Env     string `json:"env"`
	Service string `json:"service"`
	Port    string `json:"port"`
	Host    int    `json:"host"`
}

type key struct{ env, service, port string }

func (e Entry) key() key { return key{e.Env, e.Service, e.Port} }

// Assignment is the host ports of one environment.
type Assignment struct {
	ports map[key]int
	env   string
}

// HostPort returns the host port given to a service's port.
func (a Assignment) HostPort(service, port string) (int, bool) {
	h, ok := a.ports[key{a.env, service, port}]
	return h, ok
}

// Entries returns the assignment's entries, sorted by service and port.
func (a Assignment) Entries() []Entry {
	out := make([]Entry, 0, len(a.ports))
	for k, h := range a.ports {
		out = append(out, Entry{Env: k.env, Service: k.service, Port: k.port, Host: h})
	}
	sortEntries(out)
	return out
}

func sortEntries(es []Entry) {
	slices.SortFunc(es, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(a.Env, b.Env), cmp.Compare(a.Service, b.Service), cmp.Compare(a.Port, b.Port))
	})
}

type record struct {
	Entries []Entry `json:"entries"`
	Version int     `json:"version"`
}

// Allocate gives env exactly the ports in reqs, replacing whatever it had,
// and records the result. A request that names a port another environment
// holds, or that Free reports in use, is a *ConflictError; nothing is
// written then.
func (s *Store) Allocate(ctx context.Context, env string, reqs []Request) (Assignment, error) {
	if env == "" {
		return Assignment{}, ErrNoEnv
	}
	var out Assignment
	err := s.locked(ctx, true, func(rec *record) (bool, error) {
		var err error
		out, err = s.allocate(rec, env, reqs)
		return err == nil, err
	})
	return out, err
}

func (s *Store) allocate(rec *record, env string, reqs []Request) (Assignment, error) {
	a := &allocation{
		store: s,
		held:  map[int]Entry{},
		prev:  map[key]int{},
		used:  map[int]key{},
		out:   Assignment{env: env, ports: map[key]int{}},
	}
	kept := make([]Entry, 0, len(rec.Entries))
	for _, e := range rec.Entries {
		if e.Env == env {
			a.prev[e.key()] = e.Host
			continue
		}
		a.held[e.Host] = e
		kept = append(kept, e)
	}
	reqs = slices.Clone(reqs)
	slices.SortFunc(reqs, func(x, y Request) int {
		return cmp.Or(cmp.Compare(x.Service, y.Service), cmp.Compare(x.Port, y.Port))
	})
	// Named ports first, so a request for any port never takes one that a
	// later request names.
	for _, r := range reqs {
		if err := a.named(key{env, r.Service, r.Port}, r.Want); err != nil {
			return Assignment{}, err
		}
	}
	for _, r := range reqs {
		if r.Want != 0 {
			continue
		}
		if err := a.any(key{env, r.Service, r.Port}); err != nil {
			return Assignment{}, err
		}
	}
	kept = append(kept, a.out.Entries()...)
	sortEntries(kept)
	rec.Entries = kept
	return a.out, nil
}

// allocation is one Allocate call's working state.
type allocation struct {
	store *Store
	held  map[int]Entry // host -> another environment's entry
	prev  map[key]int   // this environment's ports before the call
	used  map[int]key   // hosts given in this call
	out   Assignment
}

func (a *allocation) take(k key, h int) {
	a.out.ports[k] = h
	a.used[h] = k
}

// named checks one request and takes the port it names, if any.
func (a *allocation) named(k key, want int) error {
	if _, dup := a.out.ports[k]; dup {
		return fmt.Errorf("portstore: %s/%s is requested twice", k.service, k.port)
	}
	if want < 0 || want > 65535 {
		return fmt.Errorf("portstore: %s/%s: port %d is out of range", k.service, k.port, want)
	}
	if want == 0 {
		a.out.ports[k] = 0 // marks the key taken; any() fills it in
		return nil
	}
	if e, ok := a.held[want]; ok {
		return &ConflictError{Port: want, Holder: &e}
	}
	if other, ok := a.used[want]; ok {
		return fmt.Errorf("portstore: %s/%s and %s/%s both ask for port %d",
			other.service, other.port, k.service, k.port, want)
	}
	if a.prev[k] != want && a.store.free != nil && !a.store.free(want) {
		return &ConflictError{Port: want}
	}
	a.take(k, want)
	return nil
}

// any gives a request that names no port the one it had, when that is still
// free, else the lowest free one in range.
func (a *allocation) any(k key) error {
	if h, ok := a.prev[k]; ok && a.available(h) {
		a.take(k, h)
		return nil
	}
	for p := a.store.min; p <= a.store.max; p++ {
		if a.available(p) && (a.store.free == nil || a.store.free(p)) {
			a.take(k, p)
			return nil
		}
	}
	return &ExhaustedError{Min: a.store.min, Max: a.store.max}
}

// available reports whether neither another environment nor this call has
// port p.
func (a *allocation) available(p int) bool {
	_, held := a.held[p]
	_, used := a.used[p]
	return !held && !used
}

// Lookup returns env's ports without changing anything. An environment with
// none, or a record that does not exist yet, gives an empty assignment.
func (s *Store) Lookup(ctx context.Context, env string) (Assignment, error) {
	out := Assignment{env: env, ports: map[key]int{}}
	err := s.locked(ctx, false, func(rec *record) (bool, error) {
		for _, e := range rec.Entries {
			if e.Env == env {
				out.ports[e.key()] = e.Host
			}
		}
		return false, nil
	})
	return out, err
}

// Release removes env's ports from the record. Releasing an environment
// with none is not an error.
func (s *Store) Release(ctx context.Context, env string) error {
	return s.locked(ctx, true, func(rec *record) (bool, error) {
		n := len(rec.Entries)
		rec.Entries = slices.DeleteFunc(rec.Entries, func(e Entry) bool { return e.Env == env })
		return len(rec.Entries) != n, nil
	})
}

// locked runs fn on the record under the lock, exclusive when write is
// true, and writes the record back when fn asks to.
func (s *Store) locked(ctx context.Context, write bool, fn func(*record) (bool, error)) (err error) {
	if write {
		if merr := os.MkdirAll(filepath.Dir(s.path), 0o700); merr != nil {
			return merr
		}
	}
	unlock, err := lock(ctx, s.path+".lock", write)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	rec, err := s.read()
	if err != nil {
		return err
	}
	changed, err := fn(rec)
	if err != nil || !changed {
		return err
	}
	return s.write(rec)
}

func (s *Store) read() (*record, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return &record{Version: Version}, nil
	}
	if err != nil {
		return nil, err
	}
	var rec record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, &CorruptError{Path: s.path, Reason: err.Error()}
	}
	if rec.Version != Version {
		return nil, &VersionError{Path: s.path, Version: rec.Version}
	}
	seenHost := map[int]bool{}
	seenKey := map[key]bool{}
	for _, e := range rec.Entries {
		switch {
		case e.Env == "" || e.Service == "" || e.Port == "" || e.Host < 1 || e.Host > 65535:
			return nil, &CorruptError{Path: s.path, Reason: fmt.Sprintf("entry %+v is incomplete", e)}
		case seenHost[e.Host]:
			return nil, &CorruptError{Path: s.path, Reason: fmt.Sprintf("port %d is given twice", e.Host)}
		case seenKey[e.key()]:
			return nil, &CorruptError{Path: s.path, Reason: fmt.Sprintf("%s %s/%s is listed twice", e.Env, e.Service, e.Port)}
		}
		seenHost[e.Host], seenKey[e.key()] = true, true
	}
	return &rec, nil
}

// write replaces the record atomically: a synced temporary file renamed
// into place, then the directory synced so the rename is durable.
func (s *Store) write(rec *record) error {
	rec.Version = Version
	if rec.Entries == nil {
		rec.Entries = []Entry{}
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".tmp-*")
	if err != nil {
		return err
	}
	if err := writeSynced(tmp, data); err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return syncDir(dir)
}

// writeSynced writes data to f, syncs it to disk and closes it.
func writeSynced(f *os.File, data []byte) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// syncDir syncs a directory, so a rename in it survives a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the caller chose this path; the store reads nothing else
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
