// Package toon writes TOON (Token-Oriented Object Notation,
// https://toonformat.dev), the compact format kubemon prints for agents.
//
// It covers the subset kubemon needs: ordered key/value objects, nested
// objects, tabular arrays of primitives and lists of strings. Documents are
// built in order, so field order is the caller's. Only encoding is
// implemented; the tests decode every document with the reference Go
// implementation to keep the quoting honest.
package toon

import (
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Doc is an ordered TOON object.
type Doc struct {
	items []item
}

type kind int

const (
	kindValue kind = iota
	kindObject
	kindTable
	kindList
)

type item struct {
	key    string
	kind   kind
	value  any
	object *Doc
	fields []string
	rows   [][]any
	list   []string
}

// New returns an empty document.
func New() *Doc { return &Doc{} }

// Field adds a primitive value: a string, bool, any integer or float, or nil.
func (d *Doc) Field(key string, v any) *Doc {
	d.items = append(d.items, item{key: key, kind: kindValue, value: v})
	return d
}

// Object adds a nested object.
func (d *Doc) Object(key string, o *Doc) *Doc {
	d.items = append(d.items, item{key: key, kind: kindObject, object: o})
	return d
}

// Table adds a tabular array: one row per element, values in fields order.
func (d *Doc) Table(key string, fields []string, rows [][]any) *Doc {
	d.items = append(d.items, item{key: key, kind: kindTable, fields: fields, rows: rows})
	return d
}

// List adds an array of strings, one per line.
func (d *Doc) List(key string, values []string) *Doc {
	d.items = append(d.items, item{key: key, kind: kindList, list: values})
	return d
}

// Append adds every item of o to d.
func (d *Doc) Append(o *Doc) *Doc {
	if o != nil {
		d.items = append(d.items, o.items...)
	}
	return d
}

// Without returns a copy of d without the items named keys.
func (d *Doc) Without(keys ...string) *Doc {
	drop := map[string]bool{}
	for _, k := range keys {
		drop[k] = true
	}
	out := New()
	for _, it := range d.items {
		if !drop[it.key] {
			out.items = append(out.items, it)
		}
	}
	return out
}

// Has reports whether d has an item named key.
func (d *Doc) Has(key string) bool {
	for _, it := range d.items {
		if it.key == key {
			return true
		}
	}
	return false
}

// String encodes d.
func (d *Doc) String() string {
	var b strings.Builder
	d.write(&b, 0)
	return b.String()
}

// WriteTo writes the encoded document.
func (d *Doc) WriteTo(w io.Writer) (int64, error) {
	n, err := io.WriteString(w, d.String())
	return int64(n), err
}

func (d *Doc) write(b *strings.Builder, depth int) {
	pad := strings.Repeat("  ", depth)
	for _, it := range d.items {
		key := Key(it.key)
		switch it.kind {
		case kindValue:
			fmt.Fprintf(b, "%s%s: %s\n", pad, key, Value(it.value))
		case kindObject:
			fmt.Fprintf(b, "%s%s:\n", pad, key)
			if it.object != nil {
				it.object.write(b, depth+1)
			}
		case kindTable:
			if len(it.rows) == 0 {
				fmt.Fprintf(b, "%s%s[0]:\n", pad, key)
				continue
			}
			fields := make([]string, len(it.fields))
			for i, f := range it.fields {
				fields[i] = Key(f)
			}
			fmt.Fprintf(b, "%s%s[%d]{%s}:\n", pad, key, len(it.rows), strings.Join(fields, ","))
			for _, row := range it.rows {
				cells := make([]string, len(row))
				for i, c := range row {
					cells[i] = Value(c)
				}
				fmt.Fprintf(b, "%s  %s\n", pad, strings.Join(cells, ","))
			}
		case kindList:
			fmt.Fprintf(b, "%s%s[%d]:\n", pad, key, len(it.list))
			for _, s := range it.list {
				fmt.Fprintf(b, "%s  - %s\n", pad, Value(s))
			}
		}
	}
}

var (
	bareKey   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
	numberish = regexp.MustCompile(`(?i)^-?\d+(?:\.\d+)?(?:e[+-]?\d+)?$`)
	leadZero  = regexp.MustCompile(`^0\d+$`)
)

// Key encodes an object key, quoting it unless it is a plain identifier.
func Key(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return quote(k)
}

// Value encodes a primitive value.
func Value(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return str(x)
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint:
		return strconv.FormatUint(uint64(x), 10)
	case uint32:
		return strconv.FormatUint(uint64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float32:
		return float(float64(x))
	case float64:
		return float(x)
	case fmt.Stringer:
		return str(x.String())
	}
	return str(fmt.Sprint(v))
}

func float(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	if f == 0 {
		return "0" // also -0
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// str quotes s when a decoder would otherwise read it as something else.
func str(s string) string {
	if needsQuote(s) {
		return quote(s)
	}
	return s
}

func needsQuote(s string) bool {
	switch {
	case s == "", s == "true", s == "false", s == "null":
		return true
	case strings.TrimSpace(s) != s:
		return true
	case numberish.MatchString(s), leadZero.MatchString(s):
		return true
	case strings.HasPrefix(s, "-"):
		return true
	}
	for _, r := range s {
		switch r {
		case ',', ':', '"', '\\', '[', ']', '{', '}', '\n', '\r', '\t', '|':
			return true
		}
		if r < 0x20 {
			return true
		}
	}
	return false
}

func quote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				continue // other control characters carry nothing useful
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
