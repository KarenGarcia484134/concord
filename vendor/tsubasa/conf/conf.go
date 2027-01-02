// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package conf is tsubasa's zero-dependency configuration reader. It parses a
// deliberately small, well-defined subset of TOML/INI so the project keeps its
// "no external deps" rule (Go's stdlib has no TOML parser) while still giving
// operators a commentable config file instead of a long flag string.
//
// # Supported subset
//
//	# a comment line (also allowed as a trailing comment after a value)
//	key = value                 # top-level (root) key
//
//	[section]                   # a table; following keys belong to it
//	key = value                 # addressed as "section.key"
//	"key" = value               # the same; TOML wants the quotes where a letter is not of ASCII
//
// Values:
//
//	"quoted string"   -> string (Go-style escapes, as emitted by strconv.Quote)
//	'quoted string'   -> string, as it stands
//	bare-token        -> string (anything up to a trailing # / end of line)
//	true | false      -> bool
//	123  | -7         -> int
//	1.5               -> float
//	30m | 1h30m       -> duration (via Dur, time.ParseDuration semantics)
//	["a", "b", 3]     -> array (read with Strs; elements are strings), over
//	                     several lines if need be, each with its comment
//
// Not supported (by design — keep it tiny): nested/dotted table headers,
// arrays-of-tables ([[x]]), multi-line strings, inline tables, datetimes.
// Typed access is via the Get* helpers, each taking a "section.key" (or bare
// "key" for root) and a default; Keys lists everything seen so a command can
// warn on unknown keys.
package conf

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Doc is a parsed config document. Safe for concurrent reads.
type Doc struct {
	// vals maps a fully-qualified "section.key" (root keys are bare "key") to
	// its raw value tokens. A scalar has one element; an array has its elements.
	vals  map[string][]string
	array map[string]bool
	order []string // keys in first-seen order, for stable Keys()
}

// ParseFile reads and parses the file at path.
func ParseFile(path string) (*Doc, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	d, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return d, nil
}

// Parse parses config bytes. What is wrong it says by the line and not by what is on it: that may be a password,
// or of a file that is no configuration, and whoever is told may be on another machine.
func Parse(b []byte) (*Doc, error) {
	d := &Doc{vals: map[string][]string{}, array: map[string]bool{}}
	section := ""
	lines := strings.Split(string(b), "\n")
	for next := 0; next < len(lines); {
		n := next // the line the key is on, which an error names
		next++
		line := strings.TrimSpace(stripComment(lines[n]))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("line %d: a table header without its ]", n+1)
			}
			section = strings.TrimSpace(line[1 : len(line)-1])
			if !ValidName(section) {
				return nil, fmt.Errorf("line %d: invalid table header", n+1)
			}
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			return nil, fmt.Errorf("line %d: expected key = value", n+1)
		}
		key := strings.TrimSpace(line[:eq])
		if len(key) > 2 && key[0] == '"' && key[len(key)-1] == '"' {
			key = key[1 : len(key)-1]
		}
		if !ValidName(key) {
			return nil, fmt.Errorf("line %d: invalid key", n+1)
		}
		full := key
		if section != "" {
			full = section + "." + key
		}
		rhs := strings.TrimSpace(line[eq+1:])
		// An array goes on to its eop, the closing bracket. A line that opens
		// a table is none of it: the bracket was left out. Joined by newlines,
		// which no quoted string may hold.
		for strings.HasPrefix(rhs, "[") && !strings.HasSuffix(rhs, "]") && next < len(lines) {
			more := strings.TrimSpace(stripComment(lines[next]))
			if strings.HasPrefix(more, "[") {
				break
			}
			next++
			if more != "" {
				rhs += "\n" + more
			}
		}
		vals, err := parseValue(rhs)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		if _, seen := d.vals[full]; seen {
			return nil, fmt.Errorf("line %d: duplicate key %q", n+1, full)
		}
		d.order = append(d.order, full)
		d.vals[full] = vals
		d.array[full] = strings.HasPrefix(rhs, "[")
	}
	return d, nil
}

// ValidName reports whether s can be a key: letters of any script, digits, '-' and '_'.
func ValidName(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != '_' && r != '-' {
			return false
		}
	}
	return s != "" && utf8.ValidString(s)
}

// Key is s as a file has it: in quotes, where TOML wants them.
func Key(s string) string {
	for _, r := range s {
		if r >= utf8.RuneSelf {
			return `"` + s + `"`
		}
	}
	return s
}

// unquoted is where the first of is in s that is in no string, or -1 and whether s ends in one. A ' begins one only where a
// value does: elsewhere it is one of a bare word's.
func unquoted(s string, of byte) (at int, open bool) {
	in, begins := byte(0), true
	for i := range len(s) {
		switch c := s[i]; {
		case c == in && (c == '\'' || !isEscaped(s, i)):
			in = 0
		case in != 0:
		case c == '"' && !isEscaped(s, i), c == '\'' && begins:
			in, begins = c, false
		case c == of:
			return i, false
		default:
			begins = strings.IndexByte("=[,", c) >= 0 || begins && unicode.IsSpace(rune(c))
		}
	}
	return -1, in != 0
}

// stripComment removes a trailing # comment that lies outside any quoted string.
func stripComment(s string) string {
	if i, _ := unquoted(s, '#'); i >= 0 {
		return s[:i]
	}
	return s
}

// parseValue turns the RHS of a key=value into one (scalar) or many (array)
// raw string tokens.
func parseValue(s string) ([]string, error) {
	if s == "" {
		return nil, fmt.Errorf("missing value")
	}
	if strings.HasPrefix(s, "[") {
		if !strings.HasSuffix(s, "]") {
			return nil, fmt.Errorf("array missing closing ]")
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		if inner == "" {
			return []string{}, nil
		}
		parts, err := splitTopLevel(inner)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(parts))
		for i, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				if i == len(parts)-1 { // a single trailing comma is allowed
					continue
				}
				return nil, fmt.Errorf("array contains an empty element")
			}
			v, err := parseAtom(part)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	if strings.HasSuffix(s, "]") {
		return nil, fmt.Errorf("array missing opening [")
	}
	v, err := parseAtom(s)
	if err != nil {
		return nil, err
	}
	return []string{v}, nil
}

// splitTopLevel splits an array body on commas that are outside quotes.
func splitTopLevel(s string) (parts []string, err error) {
	for rest := s; ; {
		i, open := unquoted(rest, ',')
		if open {
			return nil, notClosed(s)
		} else if i < 0 {
			return append(parts, rest), nil
		}
		parts, rest = append(parts, rest[:i]), rest[i+1:]
	}
}

// notClosed is what is wrong with s, a string in which does not end.
func notClosed(s string) error {
	if strings.Contains(s, `"""`) || strings.Contains(s, "'''") {
		return fmt.Errorf("a string over several lines is not read: write it in one, or what is in it into a file of its own")
	}
	return fmt.Errorf("unterminated quoted string")
}

// parseAtom decodes one quoted value or validates a bare token.
func parseAtom(s string) (string, error) {
	if s == "" {
		return "", fmt.Errorf("missing value")
	}
	if s[0] == '\'' {
		if s = s[1:]; s == "" || strings.IndexByte(s, '\'') != len(s)-1 {
			return "", notClosed("'" + s)
		}
		return s[:len(s)-1], nil
	}
	if s[0] != '"' {
		if strings.ContainsAny(s, `"[]`) {
			return "", errors.New("unexpected quote in a value")
		}
		return s, nil
	}
	if len(s) < 2 || s[len(s)-1] != '"' || isEscaped(s, len(s)-1) || strings.HasPrefix(s, `"""`) {
		return "", notClosed(s)
	}
	v, err := strconv.Unquote(s)
	if err != nil {
		return "", fmt.Errorf("invalid quoted string: %w", err)
	}
	return v, nil
}

// isEscaped reports whether the byte at i is preceded by an odd-length run of
// backslashes. Looking only at s[i-1] misclassifies strings ending in `\\`.
func isEscaped(s string, i int) bool {
	n := 0
	for i--; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

// Has reports whether key (a "section.key" or bare root "key") was set.
func (d *Doc) Has(key string) bool { _, ok := d.vals[key]; return ok }

// IsArray reports whether key was written with array syntax. It lets semantic
// validators reject a one-element array where a scalar is required.
func (d *Doc) IsArray(key string) bool { return d.array[key] }

// Keys returns every key seen, in first-seen order (for unknown-key warnings).
func (d *Doc) Keys() []string { return append([]string(nil), d.order...) }

// With is d with other values for some of its keys. One that is given none is taken out.
func (d *Doc) With(vals map[string][]string) *Doc {
	out := &Doc{maps.Clone(d.vals), maps.Clone(d.array), slices.Clone(d.order)}
	for key, v := range vals {
		if v != nil {
			if !d.Has(key) {
				out.order = append(out.order, key)
			}
			out.vals[key] = v
			continue
		}
		delete(out.vals, key)
		delete(out.array, key)
		out.order = slices.DeleteFunc(out.order, func(k string) bool { return k == key })
	}
	return out
}

// Str returns the string value of key, or def if unset.
func (d *Doc) Str(key, def string) string {
	if v, ok := d.vals[key]; ok && len(v) > 0 {
		return v[0]
	}
	return def
}

// Strs returns the array (or single value as a 1-element slice) at key. A key
// that was set to an empty array returns a non-nil empty slice; an unset key
// returns nil, so the two are distinguishable.
func (d *Doc) Strs(key string) []string {
	if v, ok := d.vals[key]; ok {
		out := make([]string, len(v))
		copy(out, v)
		return out
	}
	return nil
}

// Bool returns the bool at key, or def if unset/unparseable.
func (d *Doc) Bool(key string, def bool) bool {
	if v, ok := d.vals[key]; ok && len(v) > 0 {
		if b, err := strconv.ParseBool(v[0]); err == nil {
			return b
		}
	}
	return def
}

// Int returns the int at key, or def if unset/unparseable.
func (d *Doc) Int(key string, def int) int {
	if v, ok := d.vals[key]; ok && len(v) > 0 {
		if n, err := strconv.Atoi(v[0]); err == nil {
			return n
		}
	}
	return def
}

// Float returns the float at key, or def if unset/unparseable.
func (d *Doc) Float(key string, def float64) float64 {
	if v, ok := d.vals[key]; ok && len(v) > 0 {
		if f, err := strconv.ParseFloat(v[0], 64); err == nil {
			return f
		}
	}
	return def
}

// Dur returns the duration at key (Go syntax, e.g. "30m"), or def.
func (d *Doc) Dur(key string, def time.Duration) time.Duration {
	if v, ok := d.vals[key]; ok && len(v) > 0 {
		if t, err := time.ParseDuration(v[0]); err == nil {
			return t
		}
	}
	return def
}
