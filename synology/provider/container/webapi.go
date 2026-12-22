package container

import (
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	client "github.com/synology-community/go-synology"
)

// configureAPI returns the provider's client for a resource that calls DSM
// through the webapi package. It returns nil, without a diagnostic, while the
// provider has not been configured yet.
func configureAPI(providerData any, diags *diag.Diagnostics) client.Api {
	if providerData == nil {
		return nil
	}
	c, ok := providerData.(client.Api)
	if !ok {
		diags.AddError(
			"Unexpected Resource Configure Type",
			fmt.Sprintf(
				"Expected client.Api, got: %T. Please report this issue to the provider developers.",
				providerData,
			),
		)
		return nil
	}
	return c
}
