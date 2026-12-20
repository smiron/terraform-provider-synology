package settings_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/provider/settings"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

var identifier = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// normalize round-trips a value through JSON, as DSM's answers are.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return out
}

func TestPages_AreWellFormed(t *testing.T) {
	seenPages := map[string]bool{}
	for _, p := range settings.Pages() {
		t.Run(p.Name, func(t *testing.T) {
			if !identifier.MatchString(p.Name) || seenPages[p.Name] {
				t.Errorf("page name %q is not a unique identifier", p.Name)
			}
			seenPages[p.Name] = true
			if !strings.HasPrefix(p.API, "SYNO.") || p.Version < 1 {
				t.Errorf("api %q, version %d", p.API, p.Version)
			}
			if len(p.Fields) == 0 {
				t.Error("no fields")
			}
			names, keys := map[string]bool{"id": true}, map[string]string{}
			for _, f := range p.Fields {
				if !identifier.MatchString(f.Name) || names[f.Name] {
					t.Errorf("field name %q is not a unique identifier (and not id)", f.Name)
				}
				names[f.Name] = true
				for _, k := range f.Keys {
					if other, taken := keys[k]; taken {
						t.Errorf("DSM key %s is written by both %s and %s", k, other, f.Name)
					}
					keys[k] = f.Name
				}
				seen := map[string]bool{}
				for _, a := range f.Allowed {
					if seen[a] {
						t.Errorf("%s: value %q listed twice", f.Name, a)
					}
					seen[a] = true
				}
			}
		})
	}
	if len(seenPages) != 42 {
		t.Errorf("have %d pages, want 42", len(seenPages))
	}
}

// Every field writes back exactly what it read: decoding DSM's value and
// encoding the result gives DSM's value again.
func TestPages_FieldsRoundTrip(t *testing.T) {
	for _, p := range settings.Pages() {
		for _, f := range p.Fields {
			t.Run(p.Name+"."+f.Name, func(t *testing.T) {
				if f.Value.IsNull() {
					t.Fatalf("the sample %v reads as null", f.Sample)
				}
				params, err := f.Encode(f.Value, f.Sample)
				if err != nil {
					t.Fatalf("Encode: %v", err)
				}
				have, want := normalize(t, params), normalize(t, f.Written)
				if fmt.Sprint(have) != fmt.Sprint(want) {
					t.Errorf("round trip\nhave: %v\nwant: %v", have, want)
				}
			})
		}
	}
}

// hcl writes a value as an HCL literal.
func hcl(t *testing.T, v attr.Value) string {
	t.Helper()
	switch tv := v.(type) {
	case types.Bool:
		return fmt.Sprint(tv.ValueBool())
	case types.Int64:
		return fmt.Sprint(tv.ValueInt64())
	case types.String:
		return fmt.Sprintf("%q", tv.ValueString())
	case types.List:
		parts := make([]string, len(tv.Elements()))
		for i, e := range tv.Elements() {
			parts[i] = hcl(t, e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case types.Set:
		parts := make([]string, len(tv.Elements()))
		for i, e := range tv.Elements() {
			parts[i] = hcl(t, e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	t.Fatalf("no HCL for %T", v)
	return ""
}

// merge combines the samples of a page's fields into one DSM answer.
func merge(fields []settings.Field) map[string]any {
	out := map[string]any{}
	var put func(dst, src map[string]any)
	put = func(dst, src map[string]any) {
		for k, v := range src {
			if inner, ok := v.(map[string]any); ok {
				d, ok := dst[k].(map[string]any)
				if !ok {
					d = map[string]any{}
					dst[k] = d
				}
				put(d, inner)
				continue
			}
			dst[k] = v
		}
	}
	for _, f := range fields {
		put(out, f.Sample)
	}
	return out
}

// Every page works through Terraform: with every argument set to what DSM
// already has, creating the resource writes nothing and the next plan is
// empty.
func TestPages_AdoptMatchingSettings(t *testing.T) {
	for _, p := range settings.Pages() {
		t.Run(p.Name, func(t *testing.T) {
			s := webapitest.New(t)
			s.Settings(p.API, "get", "set", merge(p.Fields))
			s.SetVersion(p.API, p.Version)

			args := make([]string, 0, len(p.Fields))
			for _, f := range p.Fields {
				args = append(args, fmt.Sprintf("  %s = %s", f.Name, hcl(t, f.Value)))
			}
			sort.Strings(args)
			config := s.ProviderConfig() + fmt.Sprintf(
				"resource \"synology_settings_%s\" \"this\" {\n%s\n}\n",
				p.Name,
				strings.Join(args, "\n"),
			)

			r.UnitTest(t, r.TestCase{
				ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
				Steps: []r.TestStep{
					{
						Config: config,
						Check: func(*terraform.State) error {
							if n := len(s.Calls(p.API, "set")); n != 0 {
								return fmt.Errorf(
									"have %d writes for settings DSM already has, want 0",
									n,
								)
							}
							for _, c := range s.Calls(p.API, "get") {
								if c.Version != p.Version {
									return fmt.Errorf(
										"read at version %d, want %d",
										c.Version,
										p.Version,
									)
								}
							}
							return nil
						},
					},
					{
						Config: config,
						ConfigPlanChecks: r.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
						},
					},
					{
						ResourceName:      "synology_settings_" + p.Name + ".this",
						ImportState:       true,
						ImportStateId:     p.Name,
						ImportStateVerify: true,
					},
				},
			})
		})
	}
}
