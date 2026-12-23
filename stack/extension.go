// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	spec "github.com/blairham/stack-spec/stack"
	"go.yaml.in/yaml/v3"
)

// ExtensionDecoder decodes one extension's settings from the stack-level
// kubernetes block:
//
//	kubernetes:
//	  extensions:
//	    <name>: { ...settings... }
//
// The settings are decoded strictly into the value NewSettings returns: a
// key its type does not define is a located problem, as everywhere else in
// a stack. An extension that is not registered is a problem too.
type ExtensionDecoder interface {
	// NewSettings returns a pointer to a new, zero settings value.
	NewSettings() any
}

// rawNode keeps a YAML subtree as written, with its positions, for a
// decoder chosen after the block is read.
type rawNode struct {
	node *yaml.Node
}

// UnmarshalYAML keeps the node.
func (r *rawNode) UnmarshalYAML(n *yaml.Node) error {
	r.node = n
	return nil
}

// extensions decodes each extension's settings with its registered decoder.
func (l *loader) extensions(b spec.Block, raw map[string]rawNode) {
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		p := "kubernetes.extensions." + name
		node := raw[name].node
		dec, ok := l.exts[name]
		if !ok {
			loc := b.Location()
			if node != nil {
				loc.Line, loc.Column = node.Line, node.Column
			}
			known := slices.Sorted(maps.Keys(l.exts))
			msg := fmt.Sprintf("unknown extension %q", name)
			if len(known) > 0 {
				msg += "; the registered ones are " + strings.Join(known, ", ")
			}
			l.problems = append(l.problems, spec.Problem{Path: p, Message: msg, Location: loc})
			continue
		}
		settings := dec.NewSettings()
		if node != nil && node.Tag != "!!null" {
			l.problems = append(l.problems, decodeStrict(b.Location().File, node, p, settings)...)
		}
		l.out.Extensions[name] = settings
	}
}

// decodeStrict decodes n into out, a non-nil pointer, refusing every key
// out's type does not define. Problems are located in file at the node's
// own position.
func decodeStrict(file string, n *yaml.Node, path string, out any) []spec.Problem {
	rv := reflect.ValueOf(out)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return []spec.Problem{{Path: path, Message: fmt.Sprintf("cannot decode into %T", out), Location: at2loc(file, n)}}
	}
	var problems []spec.Problem
	unknownKeys(file, n, path, rv.Type().Elem(), &problems)
	if len(problems) > 0 {
		return problems
	}
	err := n.Decode(out)
	var te *yaml.TypeError
	switch {
	case err == nil:
	case errors.As(err, &te):
		for _, msg := range te.Errors {
			loc := at2loc(file, n)
			if rest, ok := strings.CutPrefix(msg, "line "); ok {
				if num, text, ok := strings.Cut(rest, ": "); ok {
					if line, aerr := strconv.Atoi(num); aerr == nil {
						loc.Line, loc.Column, msg = line, 0, text
					}
				}
			}
			problems = append(problems, spec.Problem{Path: path, Message: msg, Location: loc})
		}
	default:
		problems = append(problems, spec.Problem{Path: path, Message: err.Error(), Location: at2loc(file, n)})
	}
	return problems
}

func at2loc(file string, n *yaml.Node) spec.Location {
	return spec.Location{File: file, Line: n.Line, Column: n.Column}
}

// unknownKeys reports the keys of n that type t does not define,
// following the YAML library's field rules.
func unknownKeys(file string, n *yaml.Node, path string, t reflect.Type, out *[]spec.Problem) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[yaml.Unmarshaler]()) {
		return
	}
	switch t.Kind() {
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return
		}
		fields := yamlFields(t)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			p := path + "." + k.Value
			ft, ok := fields[k.Value]
			if !ok {
				*out = append(
					*out,
					spec.Problem{Path: p, Message: fmt.Sprintf("unknown field %q", k.Value), Location: at2loc(file, k)},
				)
				continue
			}
			unknownKeys(file, v, p, ft, out)
		}
	case reflect.Map, reflect.Slice, reflect.Array:
		unknownElems(file, n, path, t.Elem(), out)
	default:
	}
}

// unknownElems runs unknownKeys over the values of a mapping or the items of
// a sequence.
func unknownElems(file string, n *yaml.Node, path string, elem reflect.Type, out *[]spec.Problem) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			unknownKeys(file, n.Content[i+1], path+"."+n.Content[i].Value, elem, out)
		}
	case yaml.SequenceNode:
		for i, v := range n.Content {
			unknownKeys(file, v, fmt.Sprintf("%s[%d]", path, i), elem, out)
		}
	default:
	}
}

func yamlFields(t reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if strings.Contains(opts, "inline") {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				maps.Copy(out, yamlFields(ft))
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		out[name] = f.Type
	}
	return out
}
