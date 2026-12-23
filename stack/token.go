// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack

import (
	"fmt"
	"slices"
	"strings"

	spec "github.com/blairham/stack-spec/stack"
)

// Token names an environment fact a stack may use in an environment value
// or an exposed host, written "${<identity name>:<token>}", such as
// "${rigging:namespace}". The set is closed: a token outside it is a
// problem at load, never left in place. Anything else that looks like
// "${...}" belongs to the service and is passed through untouched. Tokens
// never read the caller's environment.
type Token string

// The tokens.
const (
	// TokenEnvironment is the environment's name, as a label value.
	TokenEnvironment Token = "environment"
	// TokenOwner is the environment's owner, as a label value; empty when
	// it has none.
	TokenOwner Token = "owner"
	// TokenNamespace is the environment's namespace.
	TokenNamespace Token = "namespace"
)

// Tokens returns every token, sorted.
func Tokens() []Token {
	return []Token{TokenEnvironment, TokenNamespace, TokenOwner}
}

// scanTokens calls fn with each token's name and its span in s, for every
// "${<name>:" in s. A token with no closing brace is reported with end -1.
func scanTokens(s, name string, fn func(tok string, start, end int)) {
	open := "${" + name + ":"
	from := 0
	for {
		i := strings.Index(s[from:], open)
		if i < 0 {
			return
		}
		start := from + i
		j := strings.IndexByte(s[start:], '}')
		if j < 0 {
			fn(s[start+len(open):], start, -1)
			return
		}
		end := start + j + 1
		fn(s[start+len(open):end-1], start, end)
		from = end
	}
}

// tokenProblems returns a message for each bad token in s.
func tokenProblems(s, name string) []string {
	var out []string
	scanTokens(s, name, func(tok string, _, end int) {
		switch {
		case end < 0:
			out = append(out, fmt.Sprintf("the token starting \"${%s:\" has no closing '}'", name))
		case !slices.Contains(Tokens(), Token(tok)):
			out = append(out, fmt.Sprintf("unknown token \"${%s:%s}\"; the tokens are %s", name, tok, tokenList(name)))
		}
	})
	return out
}

func tokenList(name string) string {
	parts := make([]string, 0, len(Tokens()))
	for _, t := range Tokens() {
		parts = append(parts, "${"+name+":"+string(t)+"}")
	}
	return strings.Join(parts, ", ")
}

// expandTokens replaces every token in s with its value. Unknown and
// unterminated tokens were refused at load, so they are left as they are.
func expandTokens(s, name string, values map[Token]string) string {
	var b strings.Builder
	last := 0
	scanTokens(s, name, func(tok string, start, end int) {
		v, ok := values[Token(tok)]
		if end < 0 || !ok {
			return
		}
		b.WriteString(s[last:start])
		b.WriteString(v)
		last = end
	})
	b.WriteString(s[last:])
	return b.String()
}

// placeholders replaces every "${...}" in s with "x", so the shape of a host
// that uses tokens can be checked before they are expanded.
func placeholders(s string) string {
	var b strings.Builder
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			break
		}
		j := strings.IndexByte(s[i:], '}')
		if j < 0 {
			break
		}
		b.WriteString(s[:i])
		b.WriteString("x")
		s = s[i+j+1:]
	}
	b.WriteString(s)
	return b.String()
}

// tokens records a located problem for each bad token in a block's scalar.
func (l *loader) tokens(b spec.Block, a at[string], path string) {
	for _, msg := range tokenProblems(a.V, l.id.Name) {
		errorf(l, b, a, path, "%s", msg)
	}
}
