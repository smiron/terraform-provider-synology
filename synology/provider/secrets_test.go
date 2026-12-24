package provider_test

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/synology-community/terraform-provider-synology/synology/provider"
)

// secretName matches attribute names that hold a secret.
var secretName = regexp.MustCompile(`(?i)(password|passwd|secret|private_key|token|passphrase|otp)`)

// sharedVersion are write-only values sent again with another one, whose
// version they share.
var sharedVersion = map[string]string{
	"synology_core_notification_webhook.headers_wo": "url_wo_version",
}

// sensitiveOnly are secrets that cannot be write-only, each with why: they
// must at least be sensitive.
var sensitiveOnly = map[string]string{
	"synology_password.password": "the resource hashes it on every plan, so it needs it in state",
	"synology_container_project.secrets.content": "the file the secret is written to is worked out from it " +
		"at plan time",
}

type attributeFlags interface {
	IsSensitive() bool
	IsWriteOnly() bool
	IsComputed() bool
	IsOptional() bool
	IsRequired() bool
}

// isText reports whether an attribute holds text, or a collection of it: a
// flag or a number named after a password is not a secret.
func isText(a schema.Attribute) bool {
	switch a.(type) {
	case schema.StringAttribute, schema.MapAttribute, schema.ListAttribute, schema.SetAttribute:
		return true
	}
	return false
}

// walk calls fn with every attribute of a schema, nested ones included, by
// its dotted path.
func walk(prefix string, attrs map[string]schema.Attribute, blocks map[string]schema.Block,
	fn func(path, name string, a schema.Attribute, siblings map[string]schema.Attribute),
) {
	for name, a := range attrs {
		p := prefix + name
		fn(p, name, a, attrs)
		switch n := a.(type) {
		case schema.SingleNestedAttribute:
			walk(p+".", n.Attributes, nil, fn)
		case schema.ListNestedAttribute:
			walk(p+".", n.NestedObject.Attributes, nil, fn)
		case schema.SetNestedAttribute:
			walk(p+".", n.NestedObject.Attributes, nil, fn)
		case schema.MapNestedAttribute:
			walk(p+".", n.NestedObject.Attributes, nil, fn)
		}
	}
	for name, b := range blocks {
		p := prefix + name + "."
		switch n := b.(type) {
		case schema.SingleNestedBlock:
			walk(p, n.Attributes, n.Blocks, fn)
		case schema.ListNestedBlock:
			walk(p, n.NestedObject.Attributes, n.NestedObject.Blocks, fn)
		case schema.SetNestedBlock:
			walk(p, n.NestedObject.Attributes, n.NestedObject.Blocks, fn)
		}
	}
}

// Every secret a resource takes is write-only and sensitive, so that it
// never lands in state; a secret DSM gives back is sensitive; and every
// write-only value has a version to send it again.
func TestSchema_SecretsAreWriteOnly(t *testing.T) {
	ctx := context.Background()
	p := provider.New()()
	var problems []string
	for _, factory := range p.Resources(ctx) {
		res := factory()
		meta := &resource.MetadataResponse{}
		res.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "synology"}, meta)
		sch := &resource.SchemaResponse{}
		res.Schema(ctx, resource.SchemaRequest{}, sch)
		walk(meta.TypeName+".", sch.Schema.Attributes, sch.Schema.Blocks,
			func(path, name string, a schema.Attribute, siblings map[string]schema.Attribute) {
				f, ok := a.(attributeFlags)
				if !ok {
					return
				}
				if _, ok := sensitiveOnly[path]; ok {
					if !f.IsSensitive() {
						problems = append(problems, path+": a secret, but not sensitive")
					}
					return
				}
				configurable := f.IsOptional() || f.IsRequired()
				if strings.HasSuffix(name, "_wo") {
					if !f.IsWriteOnly() {
						problems = append(problems, path+": named _wo, but not write-only")
					}
					version := name + "_version"
					if shared, ok := sharedVersion[path]; ok {
						version = shared
					}
					if _, ok := siblings[version]; !ok {
						problems = append(problems, path+": write-only, but has no "+version)
					}
				}
				if !isText(a) || !secretName.MatchString(name) ||
					strings.HasSuffix(name, "_version") {
					return
				}
				switch {
				case configurable && (!f.IsWriteOnly() || !f.IsSensitive()):
					problems = append(problems, path+": a secret, but not write-only and sensitive")
				case !configurable && !f.IsSensitive():
					problems = append(problems, path+": a secret DSM gives back, but not sensitive")
				}
			})
	}
	sort.Strings(problems)
	for _, m := range problems {
		t.Error(m)
	}
}
