package settings

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ resource.ResourceWithValidateConfig = &pageResource{}

// secret is a credential of a page. It makes two attributes: <name>_wo, the
// write-only value, and <name>_wo_version, which sends it when it changes.
type secret struct {
	name  string
	about string
	// key is DSM's name for it. Where DSM gives the value back, it is only
	// compared with, and never reaches state or a message.
	key        string
	validators []validator.String
	// needs are the switches that must be on for DSM to use it: DSM's form
	// does not take it otherwise.
	needs []need
}

// need is a switch by its field's name and DSM's key.
type need struct{ field, key string }

func isOn(v any) bool {
	s := fmt.Sprint(v)
	return s == "true" || s == "1"
}

func (s secret) value() string   { return s.name + "_wo" }
func (s secret) version() string { return s.name + "_wo_version" }

// addAttributes adds the secret's two attributes to a schema.
func (s secret) addAttributes(attrs map[string]schema.Attribute) {
	attrs[s.value()] = schema.StringAttribute{
		MarkdownDescription: fmt.Sprintf(
			"%s Write-only: sent on create and whenever `%s` changes, never stored. Needs `%s`, and "+
				"Terraform 1.11 or later. (DSM: `%s`)",
			s.about,
			s.version(),
			s.version(),
			s.key,
		),
		Optional: true, Sensitive: true, WriteOnly: true, Validators: s.validators,
	}
	attrs[s.version()] = schema.Int64Attribute{
		MarkdownDescription: fmt.Sprintf("Change this number to send `%s` again.", s.value()),
		Optional:            true,
		Validators:          []validator.Int64{int64validator.AtLeast(0)},
	}
}

// ValidateConfig implements resource.ResourceWithValidateConfig: a secret and
// its version are set together.
func (r *pageResource) ValidateConfig(
	ctx context.Context,
	req resource.ValidateConfigRequest,
	resp *resource.ValidateConfigResponse,
) {
	if len(r.page.secrets) == 0 && r.page.check == nil {
		return
	}
	config, diags := getValues(ctx, req.Config.Get)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if r.page.check != nil {
		if name, err := r.page.check(config); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Invalid setting", err.Error())
		}
	}
	for _, s := range r.page.secrets {
		// A value from a variable is unknown while validating, and may be null.
		if v := config[s.value()]; v != nil && !v.IsNull() && !v.IsUnknown() {
			for _, n := range s.needs {
				if on, ok := config[n.field].(types.Bool); ok && !on.IsNull() && !on.IsUnknown() &&
					!on.ValueBool() {
					resp.Diagnostics.AddAttributeError(
						path.Root(s.value()), "Setting not in use", s.offMessage(n),
					)
				}
			}
		}
		value, version := config[s.value()], config[s.version()]
		if value == nil || version == nil || value.IsUnknown() || version.IsUnknown() ||
			value.IsNull() == version.IsNull() {
			continue
		}
		missing, given := s.version(), s.value()
		if value.IsNull() {
			missing, given = given, missing
		}
		resp.Diagnostics.AddAttributeError(
			path.Root(missing),
			"Missing "+missing,
			fmt.Sprintf(
				"%s is set, but %s is not. The secret is never stored, so it is sent only when its "+
					"version changes: set both, or neither.",
				given,
				missing,
			),
		)
	}
}

func (s secret) offMessage(n need) string {
	return fmt.Sprintf(
		"%s is set, but %s is off, and DSM takes it only while that is on. Turn it on, or leave %s and "+
			"%s out.",
		s.value(),
		n.field,
		s.value(),
		s.version(),
	)
}

// refuseUnused refuses to send a secret whose service is off once params, the
// parameters of the write, are applied to current.
func (r *pageResource) refuseUnused(sent map[string]string, params, current map[string]any) error {
	for _, s := range r.page.secrets {
		if _, ok := sent[s.key]; !ok {
			continue
		}
		for _, n := range s.needs {
			v, set := params[n.key]
			if !set {
				v = current[n.key]
			}
			if !isOn(v) {
				return fmt.Errorf("%s", s.offMessage(n))
			}
		}
	}
	return nil
}

// secretsToSend are the secrets, by DSM's key, whose version differs from the
// one in prior. prior is nil on create. One DSM shows it already has is left
// out.
func (r *pageResource) secretsToSend(
	plan, config, prior values,
	current map[string]any,
) map[string]string {
	out := map[string]string{}
	for _, s := range r.page.secrets {
		value, ok := config[s.value()].(types.String)
		if !ok || value.IsNull() {
			continue
		}
		if before := prior[s.version()]; before != nil && before.Equal(plan[s.version()]) {
			continue
		}
		if have, shown := current[s.key].(string); shown && have == value.ValueString() {
			continue
		}
		out[s.key] = value.ValueString()
	}
	return out
}

// storeSecrets sets the secrets' attributes for state: never a value, and the
// versions of from.
func (r *pageResource) storeSecrets(out, from values) {
	for _, s := range r.page.secrets {
		out[s.value()] = types.StringNull()
		var version attr.Value = types.Int64Null()
		if v := from[s.version()]; v != nil && !v.IsUnknown() {
			version = v
		}
		out[s.version()] = version
	}
}

// secretsNotKept names the secrets sent that DSM shows with another value. A
// DSM that does not show one says nothing about it.
func (r *pageResource) secretsNotKept(sent map[string]string, after map[string]any) []string {
	var out []string
	for _, s := range r.page.secrets {
		want, wasSent := sent[s.key]
		if have, shown := after[s.key].(string); wasSent && shown && have != want {
			out = append(out, s.value())
		}
	}
	return out
}
