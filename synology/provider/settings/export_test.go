package settings

import "github.com/hashicorp/terraform-plugin-framework/attr"

// Exports for the tests in package settings_test.

// Page is what the tests see of a page.
type Page struct {
	Name, API string
	Version   int
	Fields    []Field
}

// Field is what the tests see of a field.
type Field struct {
	Name    string
	Keys    []string
	Allowed []string
	// Sample is a value DSM could hold for the field, and Value what the
	// field reads from it.
	Sample map[string]any
	Value  attr.Value
	// Written is what a write of Value sends: Sample, unless the field is
	// written in another form than DSM reports it.
	Written map[string]any
	// Encode writes v as the field's parameters, given DSM's answer.
	Encode func(v attr.Value, current map[string]any) (map[string]any, error)
}

// Pages returns every page.
func Pages() []Page {
	out := make([]Page, 0, len(pages))
	for _, p := range pages {
		tp := Page{Name: p.name, API: p.api, Version: p.version}
		for _, f := range p.fields {
			sample := map[string]any{}
			f.codec.sample(sample)
			value, err := f.codec.decode(sample)
			if err != nil {
				panic(p.name + "." + f.name + ": " + err.Error())
			}
			c := f.codec
			written := sample
			if w, ok := c.(interface{ sampleWritten(map[string]any) }); ok {
				written = map[string]any{}
				w.sampleWritten(written)
			}
			tp.Fields = append(tp.Fields, Field{
				Name: f.name, Keys: c.keys(), Allowed: c.allowed(), Sample: sample, Value: value,
				Written: written,
				Encode: func(v attr.Value, current map[string]any) (map[string]any, error) {
					params := map[string]any{}
					err := c.encode(v, params, current)
					return params, err
				},
			})
		}
		out = append(out, tp)
	}
	return out
}
