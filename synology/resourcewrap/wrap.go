package resourcewrap

import (
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// Wrap returns a factory for the resource, bound to its NAS and, when it can
// be imported and implements ImportIDer, with a resource identity. The
// wrapper implements the optional interfaces the resource implements and no
// others: the framework tells, for instance, whether a resource can be
// imported by whether it implements ImportState.
func Wrap(factory func() resource.Resource) func() resource.Resource {
	return func() resource.Resource {
		inner := factory()
		b := &bound{inner: inner}
		importer, importable := inner.(resource.ResourceWithImportState)
		identifier, identity := inner.(resource.ResourceWithIdentity)
		ids, hasImportID := inner.(ImportIDer)
		switch {
		case importable && identity:
			return &boundWithIdentity{boundImportable{b, importer}, identifier}
		case importable && hasImportID:
			return &boundWithImportID{boundImportable: boundImportable{b, importer}, ids: ids}
		case importable:
			return &boundImportable{b, importer}
		case identity:
			return &boundIdentityOnly{b, identifier}
		}
		return b
	}
}
