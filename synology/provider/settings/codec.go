// Package settings has one resource for each common page of DSM's settings,
// such as Control Panel > Terminal & SNMP > Terminal. Each knows its API, its
// methods and the DSM key behind every attribute, and turns DSM's codes into
// readable values, so that a configuration names none of them.
//
// They all run on one engine (resource.go): a page is described in pages.go
// as a list of fields, and each field's codec converts between a Terraform
// value and the DSM key or keys behind it.
package settings

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// kind is the Terraform type of an attribute.
type kind int

const (
	kindBool kind = iota
	kindInt
	kindString
	kindStringList
)

// codec converts one attribute between Terraform and DSM.
type codec interface {
	kind() kind
	// decode reads the attribute from DSM's answer. A key DSM does not
	// return gives null.
	decode(dsm map[string]any) (attr.Value, error)
	// encode adds the attribute to params, the parameters of a write.
	// current is DSM's answer read just before, from which an object that
	// holds the key is copied, so that its other keys are sent as they are.
	encode(v attr.Value, params, current map[string]any) error
	// sample adds a value DSM could return to dsm, for tests.
	sample(dsm map[string]any)
	// keys names the DSM keys the attribute stands for, as dotted paths.
	keys() []string
	// allowed lists the accepted values of a string attribute, if limited.
	allowed() []string
	// bounds limits an integer attribute; nil for none.
	bounds() (lo, hi *int64)
}

// keyPath is where a key is in DSM's answer: one name, or an object's name
// followed by the key in it.
type keyPath []string

func at(p ...string) keyPath { return p }

func (p keyPath) String() string { return strings.Join(p, ".") }

func (p keyPath) get(m map[string]any) (any, bool) {
	var cur any = m
	for _, k := range p {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[k]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// set puts v at p in params. An object on the way is copied from current the
// first time, so a write of one key in it sends the others as DSM has them:
// DSM replaces the whole object.
func (p keyPath) set(params, current map[string]any, v any) {
	dst, src := params, current
	for i, k := range p {
		if i == len(p)-1 {
			dst[k] = v
			return
		}
		next, ok := dst[k].(map[string]any)
		if !ok {
			srcNext, _ := src[k].(map[string]any)
			next = copyObject(srcNext)
			dst[k] = next
		}
		dst = next
		src, _ = src[k].(map[string]any)
	}
}

// sample puts v at p in m, creating objects on the way.
func (p keyPath) sample(m map[string]any, v any) {
	for _, k := range p[:len(p)-1] {
		next, ok := m[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
	m[p[len(p)-1]] = v
}

func copyObject(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if inner, ok := v.(map[string]any); ok {
			v = copyObject(inner)
		}
		out[k] = v
	}
	return out
}

func asInt(raw any) (int64, error) {
	switch t := raw.(type) {
	case json.Number:
		return t.Int64()
	case float64:
		return int64(t), nil
	case int:
		return int64(t), nil
	case int64:
		return t, nil
	case string:
		return strconv.ParseInt(strings.TrimSpace(t), 10, 64)
	}
	return 0, fmt.Errorf("%v (%T) is not a number", raw, raw)
}

// --- bool -------------------------------------------------------------------

// boolStyle is how DSM writes a bool.
type boolStyle int

const (
	boolPlain  boolStyle = iota // true, false
	boolNumber                  // 1, 0
	boolYesNo                   // "yes", "no"
)

type boolCodec struct {
	at    keyPath
	style boolStyle
}

func (c boolCodec) kind() kind              { return kindBool }
func (c boolCodec) keys() []string          { return []string{c.at.String()} }
func (c boolCodec) allowed() []string       { return nil }
func (c boolCodec) bounds() (lo, hi *int64) { return nil, nil }
func (c boolCodec) encodeValue(b bool) any {
	switch c.style {
	case boolNumber:
		if b {
			return 1
		}
		return 0
	case boolYesNo:
		if b {
			return "yes"
		}
		return "no"
	}
	return b
}

func (c boolCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.BoolNull(), nil
	}
	switch t := raw.(type) {
	case bool:
		return types.BoolValue(t), nil
	case string:
		switch strings.ToLower(t) {
		case "yes", "true", "1":
			return types.BoolValue(true), nil
		case "no", "false", "0", "":
			return types.BoolValue(false), nil
		}
		return nil, fmt.Errorf("%s: %q is not a yes or a no", c.at, t)
	}
	n, err := asInt(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.at, err)
	}
	return types.BoolValue(n != 0), nil
}

func (c boolCodec) encode(v attr.Value, params, current map[string]any) error {
	b, ok := v.(types.Bool)
	if !ok {
		return fmt.Errorf("%s: %T is not a bool", c.at, v)
	}
	c.at.set(params, current, c.encodeValue(b.ValueBool()))
	return nil
}

func (c boolCodec) sample(dsm map[string]any) { c.at.sample(dsm, c.encodeValue(true)) }

// --- int --------------------------------------------------------------------

type intCodec struct {
	at keyPath
	// asString is set where DSM keeps the number as text, such as "80".
	asString bool
	lo, hi   *int64
}

func between(lo, hi int64) (*int64, *int64) { return &lo, &hi }

func (c intCodec) kind() kind              { return kindInt }
func (c intCodec) keys() []string          { return []string{c.at.String()} }
func (c intCodec) allowed() []string       { return nil }
func (c intCodec) bounds() (lo, hi *int64) { return c.lo, c.hi }

func (c intCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.Int64Null(), nil
	}
	n, err := asInt(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.at, err)
	}
	return types.Int64Value(n), nil
}

func (c intCodec) encodeValue(n int64) any {
	if c.asString {
		return strconv.FormatInt(n, 10)
	}
	return n
}

func (c intCodec) encode(v attr.Value, params, current map[string]any) error {
	n, ok := v.(types.Int64)
	if !ok {
		return fmt.Errorf("%s: %T is not a number", c.at, v)
	}
	c.at.set(params, current, c.encodeValue(n.ValueInt64()))
	return nil
}

func (c intCodec) sample(dsm map[string]any) {
	n := int64(7)
	if c.lo != nil && n < *c.lo {
		n = *c.lo
	}
	if c.hi != nil && n > *c.hi {
		n = *c.hi
	}
	c.at.sample(dsm, c.encodeValue(n))
}

// --- string -----------------------------------------------------------------

type stringCodec struct{ at keyPath }

func (c stringCodec) kind() kind              { return kindString }
func (c stringCodec) keys() []string          { return []string{c.at.String()} }
func (c stringCodec) allowed() []string       { return nil }
func (c stringCodec) bounds() (lo, hi *int64) { return nil, nil }

func (c stringCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.StringNull(), nil
	}
	switch t := raw.(type) {
	case string:
		return types.StringValue(t), nil
	case json.Number:
		return types.StringValue(t.String()), nil
	}
	return nil, fmt.Errorf("%s: %v (%T) is not text", c.at, raw, raw)
}

func (c stringCodec) encode(v attr.Value, params, current map[string]any) error {
	s, ok := v.(types.String)
	if !ok {
		return fmt.Errorf("%s: %T is not text", c.at, v)
	}
	c.at.set(params, current, s.ValueString())
	return nil
}

func (c stringCodec) sample(dsm map[string]any) { c.at.sample(dsm, "sample") }

// --- enum -------------------------------------------------------------------

// choice is one value of an enum: its name in Terraform and its code in DSM.
type choice struct {
	name string
	dsm  any
}

// enumCodec names DSM's codes. A code DSM returns that has no name is shown
// as DSM's own text, so that nothing is hidden; configuration can only set
// the named ones.
type enumCodec struct {
	at      keyPath
	choices []choice
}

func (c enumCodec) kind() kind              { return kindString }
func (c enumCodec) keys() []string          { return []string{c.at.String()} }
func (c enumCodec) bounds() (lo, hi *int64) { return nil, nil }

func (c enumCodec) allowed() []string {
	out := make([]string, len(c.choices))
	for i, ch := range c.choices {
		out[i] = ch.name
	}
	return out
}

func (c enumCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.StringNull(), nil
	}
	text := fmt.Sprint(raw)
	for _, ch := range c.choices {
		if fmt.Sprint(ch.dsm) == text {
			return types.StringValue(ch.name), nil
		}
	}
	return types.StringValue(text), nil
}

func (c enumCodec) encode(v attr.Value, params, current map[string]any) error {
	s, ok := v.(types.String)
	if !ok {
		return fmt.Errorf("%s: %T is not text", c.at, v)
	}
	for _, ch := range c.choices {
		if ch.name == s.ValueString() {
			c.at.set(params, current, ch.dsm)
			return nil
		}
	}
	return fmt.Errorf(
		"%s: %q is not one of %s",
		c.at,
		s.ValueString(),
		strings.Join(c.allowed(), ", "),
	)
}

func (c enumCodec) sample(dsm map[string]any) { c.at.sample(dsm, c.choices[len(c.choices)-1].dsm) }

// --- list of strings --------------------------------------------------------

type stringListCodec struct{ at keyPath }

func (c stringListCodec) kind() kind              { return kindStringList }
func (c stringListCodec) keys() []string          { return []string{c.at.String()} }
func (c stringListCodec) allowed() []string       { return nil }
func (c stringListCodec) bounds() (lo, hi *int64) { return nil, nil }

func (c stringListCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.ListNull(types.StringType), nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: %v (%T) is not a list", c.at, raw, raw)
	}
	elems := make([]attr.Value, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s[%d]: %v (%T) is not text", c.at, i, item, item)
		}
		elems[i] = types.StringValue(s)
	}
	list, diags := types.ListValue(types.StringType, elems)
	if diags.HasError() {
		return nil, fmt.Errorf("%s: %s", c.at, diags)
	}
	return list, nil
}

func (c stringListCodec) encode(v attr.Value, params, current map[string]any) error {
	l, ok := v.(types.List)
	if !ok {
		return fmt.Errorf("%s: %T is not a list", c.at, v)
	}
	out := make([]string, 0, len(l.Elements()))
	for i, e := range l.Elements() {
		s, ok := e.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			return fmt.Errorf("%s[%d] is not text", c.at, i)
		}
		out = append(out, s.ValueString())
	}
	c.at.set(params, current, out)
	return nil
}

func (c stringListCodec) sample(dsm map[string]any) { c.at.sample(dsm, []any{"sample"}) }

// --- one choice over several keys -------------------------------------------

// combinedCodec is one choice that DSM keeps as several keys, the way its own
// dialog shows several flags as one list of options.
type combinedCodec struct {
	from    []string
	choices []string
	// read names the choice DSM's keys make.
	read func(dsm map[string]any) (string, bool, error)
	// write gives the keys for a choice.
	write func(choice string) map[string]any
}

func (c combinedCodec) kind() kind              { return kindString }
func (c combinedCodec) keys() []string          { return c.from }
func (c combinedCodec) allowed() []string       { return c.choices }
func (c combinedCodec) bounds() (lo, hi *int64) { return nil, nil }

func (c combinedCodec) decode(dsm map[string]any) (attr.Value, error) {
	name, ok, err := c.read(dsm)
	if err != nil {
		return nil, err
	}
	if !ok {
		return types.StringNull(), nil
	}
	return types.StringValue(name), nil
}

func (c combinedCodec) encode(v attr.Value, params, _ map[string]any) error {
	s, ok := v.(types.String)
	if !ok {
		return fmt.Errorf("%s: %T is not text", strings.Join(c.from, ", "), v)
	}
	if !slices.Contains(c.choices, s.ValueString()) {
		return fmt.Errorf("%q is not one of %s", s.ValueString(), strings.Join(c.choices, ", "))
	}
	maps.Copy(params, c.write(s.ValueString()))
	return nil
}

func (c combinedCodec) sample(dsm map[string]any) {
	maps.Copy(dsm, c.write(c.choices[len(c.choices)-1]))
}

// flag reads a bool key for a combinedCodec. A key DSM does not return reads
// as false; ok is false when no key of the codec is there at all.
func flag(dsm map[string]any, key string) (bool, error) {
	raw, ok := dsm[key]
	if !ok || raw == nil {
		return false, nil
	}
	v, err := boolCodec{at: at(key)}.decode(map[string]any{key: raw})
	if err != nil {
		return false, err
	}
	b, ok := v.(types.Bool)
	if !ok {
		return false, fmt.Errorf("%s: %T is not a bool", key, v)
	}
	return b.ValueBool(), nil
}

func anyKey(dsm map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := dsm[k]; ok && v != nil {
			return true
		}
	}
	return false
}
