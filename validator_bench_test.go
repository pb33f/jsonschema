package jsonschema_test

import (
	"fmt"
	"testing"

	"github.com/pb33f/jsonschema/v6"
)

// BenchmarkValidateString validates one scalar, the smallest validation.
func BenchmarkValidateString(b *testing.B) {
	sch := compileForTest(b, `{"type": "string", "minLength": 1}`)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := sch.Validate("value"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkValidateLargeDocument validates a nested document of 500 objects.
func BenchmarkValidateLargeDocument(b *testing.B) {
	sch := compileForTest(b, `{
		"type": "object",
		"properties": {"items": {"type": "array", "items": {"$ref": "#/$defs/item"}}},
		"$defs": {"item": {
			"type": "object",
			"required": ["id", "name"],
			"properties": {
				"id": {"type": "integer"},
				"name": {"type": "string"},
				"tags": {"type": "array", "items": {"type": "string"}},
				"meta": {"type": "object", "additionalProperties": {"type": "string"}}
			},
			"patternProperties": {"^x-": true},
			"additionalProperties": false
		}}
	}`)
	items := make([]any, 500)
	for i := range items {
		items[i] = map[string]any{
			"id": i, "name": fmt.Sprint("item", i), "tags": []any{"a", "b"},
			"meta": map[string]any{"k": "v"}, "x-note": "n",
		}
	}
	doc := map[string]any{"items": items}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := sch.Validate(doc); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkValidateNestedExtensions(b *testing.B) {
	for _, depth := range []int{1, 8, 32, 128} {
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			root := compileForTest(b, `{"type":"string"}`)
			for i := 0; i < depth; i++ {
				child := root
				root = compileForTest(b, `{"type":"string"}`)
				root.Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
					if err := ctx.Validate(child, v, nil); err != nil {
						ctx.AddErr(err)
					}
				})}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := root.Validate("x"); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
