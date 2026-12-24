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
	"regexp"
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
	// kindStringSet is a set of strings, for values whose order DSM does
	// not keep.
	kindStringSet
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
	// oneOf, if set, lists the only values DSM accepts; noneOf lists values
	// it must not be given.
	oneOf, noneOf []int64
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
	if len(c.oneOf) > 0 {
		c.at.sample(dsm, c.encodeValue(c.oneOf[0]))
		return
	}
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

type stringCodec struct {
	at keyPath
	// pattern, if set, is what a value written must match, and example a
	// value that matches it.
	pattern *regexp.Regexp
	example string
	// maxLen, if above 0, is the most characters DSM takes.
	maxLen int
}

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
	if c.pattern != nil && !c.pattern.MatchString(s.ValueString()) {
		return fmt.Errorf("%s: %q is not in the form %s", c.at, s.ValueString(), c.example)
	}
	c.at.set(params, current, s.ValueString())
	return nil
}

func (c stringCodec) sample(dsm map[string]any) {
	if c.example != "" {
		c.at.sample(dsm, c.example)
		return
	}
	c.at.sample(dsm, "sample")
}

// renamedCodec is text that DSM reports under one key and takes under another.
type renamedCodec struct {
	stringCodec
	// written is the key a write uses.
	written string
}

func (c renamedCodec) encode(v attr.Value, params, _ map[string]any) error {
	s, ok := v.(types.String)
	if !ok {
		return fmt.Errorf("%s: %T is not text", c.written, v)
	}
	params[c.written] = s.ValueString()
	return nil
}

// sampleWritten adds what a write of sample's value sends.
func (c renamedCodec) sampleWritten(dsm map[string]any) { dsm[c.written] = "sample" }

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

// --- algorithms DSM lists with a flag ---------------------------------------

// algorithmsCodec is a list of algorithms that DSM reports as every
// algorithm it supports, each an object with its name and whether it is in
// use, and that it takes back as the names to use. The attribute is the
// names in use.
type algorithmsCodec struct{ at keyPath }

func (c algorithmsCodec) kind() kind              { return kindStringSet }
func (c algorithmsCodec) keys() []string          { return []string{c.at.String()} }
func (c algorithmsCodec) allowed() []string       { return nil }
func (c algorithmsCodec) bounds() (lo, hi *int64) { return nil, nil }

// supported reads DSM's list: every name, and the names in use.
func (c algorithmsCodec) supported(dsm map[string]any) (all, inUse []string, ok bool, err error) {
	raw, found := c.at.get(dsm)
	if !found || raw == nil {
		return nil, nil, false, nil
	}
	items, isList := raw.([]any)
	if !isList {
		return nil, nil, false, fmt.Errorf("%s: %v (%T) is not a list", c.at, raw, raw)
	}
	for i, item := range items {
		// A bare name is taken as an algorithm in use.
		if name, isText := item.(string); isText {
			all = append(all, name)
			inUse = append(inUse, name)
			continue
		}
		obj, isObj := item.(map[string]any)
		name, isText := obj["name"].(string)
		if !isObj || !isText {
			return nil, nil, false, fmt.Errorf("%s[%d]: %v is not an algorithm", c.at, i, item)
		}
		all = append(all, name)
		if obj["in_use"] == true {
			inUse = append(inUse, name)
		}
	}
	return all, inUse, true, nil
}

func (c algorithmsCodec) decode(dsm map[string]any) (attr.Value, error) {
	_, inUse, ok, err := c.supported(dsm)
	if err != nil || !ok {
		return types.SetNull(types.StringType), err
	}
	elems := make([]attr.Value, len(inUse))
	for i, name := range inUse {
		elems[i] = types.StringValue(name)
	}
	return types.SetValueMust(types.StringType, elems), nil
}

func (c algorithmsCodec) encode(v attr.Value, params, current map[string]any) error {
	l, ok := v.(types.Set)
	if !ok {
		return fmt.Errorf("%s: %T is not a set", c.at, v)
	}
	all, _, listed, err := c.supported(current)
	if err != nil {
		return err
	}
	out := make([]string, 0, len(l.Elements()))
	for i, e := range l.Elements() {
		s, ok := e.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			return fmt.Errorf("%s[%d] is not text", c.at, i)
		}
		if listed && !slices.Contains(all, s.ValueString()) {
			return fmt.Errorf(
				"%s: this DSM does not support %q; it supports %s",
				c.at, s.ValueString(), strings.Join(all, ", "),
			)
		}
		out = append(out, s.ValueString())
	}
	if len(out) == 0 {
		return fmt.Errorf("%s: at least one algorithm is needed", c.at)
	}
	c.at.set(params, current, out)
	return nil
}

func (c algorithmsCodec) sample(dsm map[string]any) {
	c.at.sample(dsm, []any{
		map[string]any{
			"name":             "sample",
			"in_use":           true,
			"hardware_support": false,
			"security_level":   2,
		},
		map[string]any{
			"name":             "unused",
			"in_use":           false,
			"hardware_support": false,
			"security_level":   0,
		},
	})
}

// sampleWritten adds what a write of sample's value sends: the names in use.
func (c algorithmsCodec) sampleWritten(dsm map[string]any) { c.at.sample(dsm, []any{"sample"}) }

// --- list of names between slashes ------------------------------------------

// slashListCodec is a list of names that DSM keeps as one string, each name
// between slashes: "/*.tmp/Thumbs.db/". DSM ignores an empty string, so a
// list cannot be emptied that way.
type slashListCodec struct{ at keyPath }

func (c slashListCodec) kind() kind              { return kindStringList }
func (c slashListCodec) keys() []string          { return []string{c.at.String()} }
func (c slashListCodec) allowed() []string       { return nil }
func (c slashListCodec) bounds() (lo, hi *int64) { return nil, nil }

func (c slashListCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.ListNull(types.StringType), nil
	}
	s, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("%s: %v (%T) is not text", c.at, raw, raw)
	}
	elems := []attr.Value{}
	for _, name := range strings.Split(strings.Trim(s, "/"), "/") {
		if name != "" {
			elems = append(elems, types.StringValue(name))
		}
	}
	return types.ListValueMust(types.StringType, elems), nil
}

func (c slashListCodec) encode(v attr.Value, params, current map[string]any) error {
	l, ok := v.(types.List)
	if !ok {
		return fmt.Errorf("%s: %T is not a list", c.at, v)
	}
	var b strings.Builder
	for i, e := range l.Elements() {
		s, ok := e.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() || s.ValueString() == "" ||
			strings.Contains(s.ValueString(), "/") {
			return fmt.Errorf("%s[%d]: each pattern must be text without a slash", c.at, i)
		}
		b.WriteString("/" + s.ValueString())
	}
	if b.Len() == 0 {
		return fmt.Errorf(
			"%s: DSM keeps the patterns it has when given none; to stop using them, turn them off",
			c.at,
		)
	}
	c.at.set(params, current, b.String()+"/")
	return nil
}

func (c slashListCodec) sample(dsm map[string]any) { c.at.sample(dsm, "/sample/") }

// --- a value sent with another ----------------------------------------------

// withCodec is a codec whose writes also carry another key, as DSM has it
// when configuration does not set it: DSM resets some keys when a related
// one is written without them.
type withCodec struct {
	codec
	carry keyPath
}

func (c withCodec) encode(v attr.Value, params, current map[string]any) error {
	if err := c.codec.encode(v, params, current); err != nil {
		return err
	}
	if _, set := c.carry.get(params); !set {
		if have, ok := c.carry.get(current); ok {
			c.carry.set(params, current, have)
		}
	}
	return nil
}

// --- days of the week as seven flags ----------------------------------------

// weekDays are the days of the week, in the order DSM lists their flags.
var weekDays = []string{
	"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday",
}

// weekCodec is a set of days of the week that DSM keeps as a list of seven
// flags, Sunday first.
type weekCodec struct{ at keyPath }

func (c weekCodec) kind() kind              { return kindStringSet }
func (c weekCodec) keys() []string          { return []string{c.at.String()} }
func (c weekCodec) allowed() []string       { return weekDays }
func (c weekCodec) bounds() (lo, hi *int64) { return nil, nil }

func (c weekCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.SetNull(types.StringType), nil
	}
	flags, ok := raw.([]any)
	if !ok || len(flags) != len(weekDays) {
		return nil, fmt.Errorf("%s: %v is not a flag for each day of the week", c.at, raw)
	}
	elems := []attr.Value{}
	for i, f := range flags {
		v, err := boolCodec{at: at("day")}.decode(map[string]any{"day": f})
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", c.at, i, err)
		}
		if b, isBool := v.(types.Bool); isBool && b.ValueBool() {
			elems = append(elems, types.StringValue(weekDays[i]))
		}
	}
	return types.SetValueMust(types.StringType, elems), nil
}

func (c weekCodec) encode(v attr.Value, params, current map[string]any) error {
	set, ok := v.(types.Set)
	if !ok {
		return fmt.Errorf("%s: %T is not a set", c.at, v)
	}
	flags := make([]bool, len(weekDays))
	for _, e := range set.Elements() {
		s, isText := e.(types.String)
		i := slices.Index(weekDays, s.ValueString())
		if !isText || s.IsNull() || s.IsUnknown() || i < 0 {
			return fmt.Errorf("%s: %v is not a day of the week", c.at, e)
		}
		flags[i] = true
	}
	c.at.set(params, current, flags)
	return nil
}

func (c weekCodec) sample(dsm map[string]any) {
	c.at.sample(dsm, []any{false, true, false, false, false, false, true})
}

// --- a folder by its path, kept without the leading slash -------------------

// sharePathCodec is a folder that DSM keeps as its path without the leading
// slash, such as "media/tftp", and that the attribute shows as the NAS path
// "/media/tftp". DSM refuses an empty path, so it cannot be cleared.
type sharePathCodec struct{ at keyPath }

func (c sharePathCodec) kind() kind              { return kindString }
func (c sharePathCodec) keys() []string          { return []string{c.at.String()} }
func (c sharePathCodec) allowed() []string       { return nil }
func (c sharePathCodec) bounds() (lo, hi *int64) { return nil, nil }

func (c sharePathCodec) decode(dsm map[string]any) (attr.Value, error) {
	raw, ok := c.at.get(dsm)
	if !ok || raw == nil {
		return types.StringNull(), nil
	}
	s, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("%s: %v (%T) is not text", c.at, raw, raw)
	}
	if s == "" {
		return types.StringValue(""), nil
	}
	return types.StringValue("/" + strings.TrimPrefix(s, "/")), nil
}

func (c sharePathCodec) encode(v attr.Value, params, current map[string]any) error {
	s, ok := v.(types.String)
	if !ok {
		return fmt.Errorf("%s: %T is not text", c.at, v)
	}
	p := s.ValueString()
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	valid := strings.HasPrefix(p, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			valid = false
		}
	}
	if !valid {
		return fmt.Errorf(
			"%s: %q is not a folder's path on the NAS, such as /media/tftp; DSM keeps a folder once it has one",
			c.at,
			p,
		)
	}
	c.at.set(params, current, strings.Join(parts, "/"))
	return nil
}

func (c sharePathCodec) sample(dsm map[string]any) { c.at.sample(dsm, "media/tftp") }
