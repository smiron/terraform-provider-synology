package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

// noCtx is passed where the framework asks for a context to read a value's
// type, which uses none.
var noCtx = context.Background()

// Decode parses JSON keeping numbers exact: a DSM id or size must not pass
// through a float64 on its way into Terraform state.
func Decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// FromJSON converts a value decoded by Decode into the Terraform value an HCL
// literal of the same shape would have: an object for a JSON object, a tuple
// for an array. Matching HCL's own typing is what lets a value read from DSM
// compare equal to the one written in configuration.
func FromJSON(v any) (attr.Value, error) {
	switch t := v.(type) {
	case nil:
		return types.DynamicNull(), nil
	case bool:
		return types.BoolValue(t), nil
	case string:
		return types.StringValue(t), nil
	case json.Number:
		return numberValue(t)
	case float64:
		return types.NumberValue(big.NewFloat(t)), nil
	case []any:
		return projectElements(t, nil)
	case map[string]any:
		attrs := make(map[string]attr.Value, len(t))
		attrTypes := make(map[string]attr.Type, len(t))
		for k, e := range t {
			ev, err := FromJSON(e)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			attrs[k] = ev
			attrTypes[k] = ev.Type(noCtx)
		}
		ov, diags := types.ObjectValue(attrTypes, attrs)
		if diags.HasError() {
			return nil, fmt.Errorf("building an object: %s", diags)
		}
		return ov, nil
	}
	return nil, fmt.Errorf("unsupported JSON value of type %T", v)
}

func numberValue(n json.Number) (attr.Value, error) {
	f, ok := new(big.Float).SetPrec(512).SetString(n.String())
	if !ok {
		return nil, fmt.Errorf("%q is not a number", n.String())
	}
	return types.NumberValue(f), nil
}

// unwrap returns the value inside a dynamic value, and v itself otherwise.
func unwrap(v attr.Value) attr.Value {
	for {
		d, ok := v.(basetypes.DynamicValue)
		if !ok || d.IsNull() || d.IsUnknown() {
			return v
		}
		v = d.UnderlyingValue()
	}
}

func usable(v attr.Value) bool {
	return v != nil && !v.IsNull() && !v.IsUnknown()
}

// isNull reports whether v is null, itself or inside a dynamic value.
func isNull(v attr.Value) bool {
	if v == nil {
		return true
	}
	u := unwrap(v)
	return u == nil || u.IsNull()
}

// Project converts v, decoded by Decode, into a Terraform value shaped like
// the value the user wrote ("like"), so the two can be compared.
//
// DSM answers a settings request with more than the settings: status, limits,
// what the hardware supports. Comparing all of it would report a change on
// every plan. So an object keeps only the keys "like" has, at every depth, and
// a list is matched element by element. A scalar takes the type "like" has
// where the text allows it, since DSM returns some numbers and booleans as
// strings. Where the shapes cannot be reconciled the value is converted as
// FromJSON would, which then differs from "like" and shows as a change.
//
// A key whose value in "like" is null is one the user does not manage: an
// object variable with optional attributes produces such keys. It stays null
// whatever DSM has, and ToJSON does not send it.
func Project(v any, like attr.Value) (attr.Value, error) {
	like = unwrap(like)
	if !usable(like) {
		return FromJSON(v)
	}

	switch l := like.(type) {
	case basetypes.StringValue:
		switch t := v.(type) {
		case string:
			return types.StringValue(t), nil
		case json.Number:
			return types.StringValue(t.String()), nil
		case bool:
			return types.StringValue(strconv.FormatBool(t)), nil
		}

	case basetypes.NumberValue, basetypes.Int64Value, basetypes.Int32Value,
		basetypes.Float64Value, basetypes.Float32Value:
		switch t := v.(type) {
		case json.Number:
			return numberValue(t)
		case string:
			if f, ok := new(big.Float).SetPrec(512).SetString(t); ok {
				return types.NumberValue(f), nil
			}
		}

	case basetypes.BoolValue:
		switch t := v.(type) {
		case bool:
			return types.BoolValue(t), nil
		case string:
			if t == "true" || t == "false" {
				return types.BoolValue(t == "true"), nil
			}
		}

	case basetypes.ObjectValue:
		if m, ok := v.(map[string]any); ok {
			return projectKeys(m, l.Attributes())
		}

	case basetypes.MapValue:
		if m, ok := v.(map[string]any); ok {
			pv, err := projectKeys(m, l.Elements())
			if err != nil {
				return nil, err
			}
			return mapOf(pv, l.ElementType(noCtx)), nil
		}

	case basetypes.TupleValue:
		if a, ok := v.([]any); ok {
			return projectElements(a, l.Elements())
		}

	case basetypes.ListValue:
		if a, ok := v.([]any); ok {
			tv, err := projectElements(a, l.Elements())
			if err != nil {
				return nil, err
			}
			return collection(tv, l.ElementType(noCtx), false), nil
		}

	case basetypes.SetValue:
		if a, ok := v.([]any); ok {
			// A set has no order to match elements by: each takes the
			// shape of the set's first element.
			var first attr.Value
			if elems := l.Elements(); len(elems) > 0 {
				first = elems[0]
			}
			shaped := make([]attr.Value, len(a))
			for i := range a {
				shaped[i] = first
			}
			tv, err := projectElements(a, shaped)
			if err != nil {
				return nil, err
			}
			return collection(tv, l.ElementType(noCtx), true), nil
		}
	}

	return FromJSON(v)
}

// projectKeys builds an object with the keys of like, taking each value from
// m. A key DSM did not return becomes null, which differs from what the user
// wrote and so shows as a change. A key that is null in like is not managed
// and is returned as it is.
func projectKeys(m map[string]any, like map[string]attr.Value) (attr.Value, error) {
	attrs := make(map[string]attr.Value, len(like))
	attrTypes := make(map[string]attr.Type, len(like))
	for k, lv := range like {
		var (
			pv  attr.Value
			err error
		)
		raw, present := m[k]
		switch {
		case isNull(lv):
			pv = lv
		case present:
			pv, err = Project(raw, lv)
		default:
			pv = nullLike(lv)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		attrs[k] = pv
		attrTypes[k] = pv.Type(noCtx)
	}
	ov, diags := types.ObjectValue(attrTypes, attrs)
	if diags.HasError() {
		return nil, fmt.Errorf("building an object: %s", diags)
	}
	return ov, nil
}

// nullLike returns a null of the type of v.
func nullLike(v attr.Value) attr.Value {
	v = unwrap(v)
	switch t := v.(type) {
	case basetypes.StringValue:
		return types.StringNull()
	case basetypes.BoolValue:
		return types.BoolNull()
	case basetypes.NumberValue, basetypes.Int64Value, basetypes.Int32Value,
		basetypes.Float64Value, basetypes.Float32Value:
		return types.NumberNull()
	case basetypes.ObjectValue:
		return types.ObjectNull(t.AttributeTypes(noCtx))
	case basetypes.TupleValue:
		return types.TupleNull(t.ElementTypes(noCtx))
	case basetypes.ListValue:
		return types.ListNull(t.ElementType(noCtx))
	case basetypes.SetValue:
		return types.SetNull(t.ElementType(noCtx))
	case basetypes.MapValue:
		return types.MapNull(t.ElementType(noCtx))
	}
	return types.DynamicNull()
}

// projectElements converts a JSON array into a tuple, shaping element i like
// like[i]. Elements past the end of like are converted as FromJSON would.
func projectElements(a []any, like []attr.Value) (attr.Value, error) {
	elems := make([]attr.Value, len(a))
	elemTypes := make([]attr.Type, len(a))
	for i, raw := range a {
		var lv attr.Value
		if i < len(like) {
			lv = like[i]
		}
		ev, err := Project(raw, lv)
		if err != nil {
			return nil, fmt.Errorf("[%d]: %w", i, err)
		}
		elems[i] = ev
		elemTypes[i] = ev.Type(noCtx)
	}
	tv, diags := types.TupleValue(elemTypes, elems)
	if diags.HasError() {
		return nil, fmt.Errorf("building a tuple: %s", diags)
	}
	return tv, nil
}

// collection turns a tuple into a list or set of elemType when every element
// has that type, and returns the tuple unchanged otherwise: the changed type
// then shows as a change.
func collection(tuple attr.Value, elemType attr.Type, set bool) attr.Value {
	tv, ok := tuple.(basetypes.TupleValue)
	if !ok {
		return tuple
	}
	for _, e := range tv.Elements() {
		if !e.Type(noCtx).Equal(elemType) {
			return tuple
		}
	}
	if set {
		if sv, diags := types.SetValue(elemType, tv.Elements()); !diags.HasError() {
			return sv
		}
		return tuple
	}
	if lv, diags := types.ListValue(elemType, tv.Elements()); !diags.HasError() {
		return lv
	}
	return tuple
}

// mapOf turns an object into a map of elemType when every attribute has that
// type, and returns the object unchanged otherwise.
func mapOf(object attr.Value, elemType attr.Type) attr.Value {
	ov, ok := object.(basetypes.ObjectValue)
	if !ok {
		return object
	}
	for _, e := range ov.Attributes() {
		if !e.Type(noCtx).Equal(elemType) {
			return object
		}
	}
	if mv, diags := types.MapValue(elemType, ov.Attributes()); !diags.HasError() {
		return mv
	}
	return object
}

// ToJSON converts a Terraform value into a Go value that encoding/json writes
// as the matching JSON. An unknown value is an error: it cannot be sent. A
// key of an object or map whose value is null is left out: null means the key
// is not managed, and DSM would take a literal null for a value.
func ToJSON(v attr.Value) (any, error) {
	v = unwrap(v)
	if v == nil || v.IsNull() {
		return nil, nil
	}
	if v.IsUnknown() {
		return nil, fmt.Errorf("value is not known yet")
	}

	switch t := v.(type) {
	case basetypes.StringValue:
		return t.ValueString(), nil
	case basetypes.BoolValue:
		return t.ValueBool(), nil
	case basetypes.NumberValue:
		return jsonNumber(t.ValueBigFloat()), nil
	case basetypes.Int64Value:
		return t.ValueInt64(), nil
	case basetypes.Int32Value:
		return t.ValueInt32(), nil
	case basetypes.Float64Value:
		return jsonNumber(big.NewFloat(t.ValueFloat64())), nil
	case basetypes.Float32Value:
		return jsonNumber(big.NewFloat(float64(t.ValueFloat32()))), nil
	case basetypes.ObjectValue:
		return jsonMap(t.Attributes())
	case basetypes.MapValue:
		return jsonMap(t.Elements())
	case basetypes.TupleValue:
		return jsonList(t.Elements())
	case basetypes.ListValue:
		return jsonList(t.Elements())
	case basetypes.SetValue:
		return jsonList(t.Elements())
	}
	return nil, fmt.Errorf("unsupported value of type %T", v)
}

// jsonNumber writes a whole number without an exponent or a decimal point:
// DSM rejects "2.222e+03" where it expects a port.
func jsonNumber(f *big.Float) json.Number {
	if f.IsInt() {
		i, _ := f.Int(nil)
		return json.Number(i.String())
	}
	return json.Number(f.Text('g', -1))
}

func jsonMap(m map[string]attr.Value) (any, error) {
	out := make(map[string]any, len(m))
	for k, e := range m {
		if isNull(e) {
			continue
		}
		ev, err := ToJSON(e)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = ev
	}
	return out, nil
}

func jsonList(l []attr.Value) (any, error) {
	out := make([]any, len(l))
	for i, e := range l {
		ev, err := ToJSON(e)
		if err != nil {
			return nil, fmt.Errorf("[%d]: %w", i, err)
		}
		out[i] = ev
	}
	return out, nil
}

// ToParams converts a Terraform object or map into call parameters. A null
// value gives no parameters.
func ToParams(v attr.Value) (Params, error) {
	j, err := ToJSON(v)
	if err != nil {
		return nil, err
	}
	if j == nil {
		return Params{}, nil
	}
	m, ok := j.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("must be an object, with one attribute per parameter")
	}
	return Params(m), nil
}

// IsObject reports whether v is an object or a map: the only shapes that
// name parameters.
func IsObject(v attr.Value) bool {
	switch unwrap(v).(type) {
	case basetypes.ObjectValue, basetypes.MapValue:
		return true
	}
	return false
}
