package core

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/synology-community/go-synology"
)

// dataSourceClient gives a data source the provider's client. Data sources
// embed it for its Configure method.
type dataSourceClient struct {
	client synology.Api
}

// Configure implements datasource.DataSourceWithConfigure.
func (d *dataSourceClient) Configure(
	_ context.Context,
	req datasource.ConfigureRequest,
	resp *datasource.ConfigureResponse,
) {
	d.client = configureClient(req.ProviderData, &resp.Diagnostics)
}

// The schema helpers below build the read-only attributes data sources are
// made of.

func computedString(description string) schema.StringAttribute {
	return schema.StringAttribute{MarkdownDescription: description, Computed: true}
}

func computedBool(description string) schema.BoolAttribute {
	return schema.BoolAttribute{MarkdownDescription: description, Computed: true}
}

func computedInt(description string) schema.Int64Attribute {
	return schema.Int64Attribute{MarkdownDescription: description, Computed: true}
}

func computedStringSet(description string) schema.SetAttribute {
	return schema.SetAttribute{
		MarkdownDescription: description,
		Computed:            true,
		ElementType:         types.StringType,
	}
}

func computedList(
	description string,
	attributes map[string]schema.Attribute,
) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		MarkdownDescription: description,
		Computed:            true,
		NestedObject:        schema.NestedAttributeObject{Attributes: attributes},
	}
}

// withName returns attributes with a "name" attribute added.
func withName(
	name schema.Attribute,
	attributes map[string]schema.Attribute,
) map[string]schema.Attribute {
	out := make(map[string]schema.Attribute, len(attributes)+1)
	for k, v := range attributes {
		out[k] = v
	}
	out["name"] = name
	return out
}

// dsmObject is one object of a DSM reply, read leniently. A data source
// reports what DSM returned, and several of these replies are known only
// from DSM's UI or from a DSM that had none of the objects (a Virtual DSM
// has no disks), so a key DSM leaves out, or sends with another type than
// expected, reads as null instead of failing the read.
type dsmObject map[string]json.RawMessage

// isJSONNull reports whether raw is JSON's null.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// text reads key as text: a string as it is, a number in its JSON spelling.
// A null value reads as missing.
func (o dsmObject) text(key string) (string, bool) {
	raw, ok := o[key]
	if !ok || isJSONNull(raw) {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&n) == nil {
		return n.String(), true
	}
	return "", false
}

// str is text as a Terraform value, null when DSM did not send it.
func (o dsmObject) str(key string) types.String {
	if s, ok := o.text(key); ok {
		return types.StringValue(s)
	}
	return types.StringNull()
}

// integer reads a whole number DSM sends as a JSON number or as a decimal
// string, as it does for sizes in bytes ("1099511627776"). Anything else,
// an empty string included, reads as null.
func (o dsmObject) integer(key string) types.Int64 {
	s, ok := o.text(key)
	if !ok {
		return types.Int64Null()
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return types.Int64Value(n)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f != math.Trunc(f) || math.Abs(f) > math.MaxInt64 {
		return types.Int64Null()
	}
	return types.Int64Value(int64(f))
}

// boolean reads a JSON boolean, or the strings "true" and "false".
func (o dsmObject) boolean(key string) types.Bool {
	raw, ok := o[key]
	if !ok || isJSONNull(raw) {
		return types.BoolNull()
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return types.BoolValue(b)
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if b, err := strconv.ParseBool(s); err == nil {
			return types.BoolValue(b)
		}
	}
	return types.BoolNull()
}

// object reads a nested object, or nil.
func (o dsmObject) object(key string) dsmObject {
	var out dsmObject
	if raw, ok := o[key]; ok {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// stringValues converts strings to Terraform values.
func stringValues(values []string) []types.String {
	out := make([]types.String, 0, len(values))
	for _, v := range values {
		out = append(out, types.StringValue(v))
	}
	return out
}
