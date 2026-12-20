package util

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestRequiresReplaceUnlessImported(t *testing.T) {
	ctx := context.Background()
	sch := schema.Schema{Attributes: map[string]schema.Attribute{
		"content": schema.StringAttribute{Optional: true},
		"url":     schema.StringAttribute{Optional: true},
	}}
	type model struct {
		Content types.String `tfsdk:"content"`
		URL     types.String `tfsdk:"url"`
	}
	cases := []struct {
		name  string
		prior model
		plan  types.String
		want  bool
	}{
		{
			"imported: no source in state",
			model{types.StringNull(), types.StringNull()},
			types.StringValue("x"),
			false,
		},
		{
			"new content",
			model{types.StringValue("x"), types.StringNull()},
			types.StringValue("y"),
			true,
		},
		{
			"from url to content",
			model{types.StringNull(), types.StringValue("https://x")},
			types.StringValue("y"),
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := tfsdk.State{Schema: sch}
			state.Set(ctx, tc.prior)
			plan := tfsdk.Plan{Schema: sch}
			planned := tc.prior
			planned.Content = tc.plan
			plan.Set(ctx, planned)
			req := planmodifier.StringRequest{
				Path: path.Root("content"), State: state, Plan: plan,
				StateValue: tc.prior.Content, PlanValue: tc.plan, ConfigValue: tc.plan,
			}
			resp := &planmodifier.StringResponse{PlanValue: tc.plan}

			RequiresReplaceUnlessImported("content", "url").PlanModifyString(ctx, req, resp)

			if resp.RequiresReplace != tc.want {
				t.Errorf("RequiresReplace = %v, want %v", resp.RequiresReplace, tc.want)
			}
		})
	}
}
