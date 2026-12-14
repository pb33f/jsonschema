package jsonschema_test

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/pb33f/jsonschema/v6"
	"github.com/pb33f/jsonschema/v6/kind"
)

func TestInvalidFloats(t *testing.T) {
	c := jsonschema.NewCompiler()
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(`{"minimum": 0}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AddResource("schema.json", doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}

	values := []float64{math.NaN(), math.Inf(1), math.Inf(-1)}
	for _, v := range values {
		err := sch.Validate(v)
		if err == nil {
			t.Errorf("Validate(%v) = nil, want error", v)
		}
	}
}

func TestDepthLimit(t *testing.T) {
	sch := compileForTest(t, `{"items":{"$ref":"#"}}`)
	v := []any{}
	for i := 0; i < 200000; i++ {
		v = []any{v}
	}
	var err *jsonschema.ValidationError
	if !errors.As(sch.Validate(v), &err) || len(err.Causes) != 1 {
		t.Fatal("expected a single depth error")
	}
	cause := err.Causes[0]
	if _, ok := cause.ErrorKind.(*kind.DepthLimit); !ok {
		t.Fatalf("expected depth limit, got %T", cause.ErrorKind)
	}
	out := err.BasicOutput()
	if len(out.Errors) != 1 || out.Errors[0].KeywordLocation != "/items" ||
		out.Errors[0].InstanceLocation != strings.Repeat("/0", 10001) ||
		out.Errors[0].Error == nil || out.Errors[0].Error.String() != "depth limit exceeded" {
		t.Fatal("basic output must identify the failing schema and the complete instance path")
	}
	if cause.SchemaURL != sch.Items2020.Location || len(cause.InstanceLocation) != 10001 {
		t.Fatalf("unexpected schema %q at depth %d", cause.SchemaURL, len(cause.InstanceLocation))
	}
}

// Give the schema two levels of remaining depth so every branch exercises
// the real limit without building a separate 10,001-element tree per case.
func TestDepthLimitThroughApplicators(t *testing.T) {
	for _, test := range []struct{ name, schema string }{
		{"not", `{"not":{"items":{"items":{"items":true}}}}`},
		{"if", `{"if":{"items":{"items":{"items":true}}},"then":false,"else":true}`},
		{"allOf", `{"items":{"allOf":[{"$ref":"#"}]}}`},
		{"anyOf", `{"items":{"anyOf":[{"$ref":"#"},true]}}`},
		{"oneOf", `{"oneOf":[true,{"items":{"items":{"items":true}}}]}`},
		{"contains", `{"minContains":0,"contains":{"items":{"items":true}}}`},
		{"siblings", `{"maxItems":0,"items":{"$ref":"#"}}`},
		{"additionalItems", `{"$schema":"http://json-schema.org/draft-07/schema#","items":[true],"additionalItems":{"items":{"items":true}}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := compileForTest(t, `{"type":"array"}`)
			child := compileForTest(t, test.schema)
			root.Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
				if err := ctx.Validate(child, v, make([]string, 9998)); err != nil {
					ctx.AddErrors([]*jsonschema.ValidationError{err.(*jsonschema.ValidationError)}, &kind.Group{})
				}
			})}
			var err *jsonschema.ValidationError
			if !errors.As(root.Validate([]any{[]any{[]any{0}}, []any{[]any{1}}}), &err) || len(err.Causes) != 1 {
				t.Fatal("expected one terminal error")
			}
			cause := err.Causes[0]
			if _, ok := cause.ErrorKind.(*kind.DepthLimit); !ok || len(cause.InstanceLocation) != 10001 || len(cause.Causes) != 0 {
				t.Fatalf("got %T at depth %d with %d causes", cause.ErrorKind, len(cause.InstanceLocation), len(cause.Causes))
			}
		})
	}
}

func TestDepthLimitStopsTraversal(t *testing.T) {
	const draft7 = `"$schema":"http://json-schema.org/draft-07/schema#",`
	arr := []any{1, 2, 3}
	obj := map[string]any{"a": 1, "b": 2}
	for _, test := range []struct {
		name, schema string
		value        any
	}{
		{"items", `{"items":true}`, arr},
		{"prefixItems", `{"prefixItems":[true,true]}`, arr},
		{"draft7Items", `{` + draft7 + `"items":true}`, arr},
		{"tuple", `{` + draft7 + `"items":[true,true]}`, arr},
		{"unevaluatedItems", `{"unevaluatedItems":false}`, arr},
		{"properties", `{"properties":{"a":true,"b":true}}`, obj},
		{"pattern", `{"patternProperties":{"^":true}}`, obj},
		{"additionalProperties", `{"additionalProperties":{}}`, obj},
		{"unevaluatedProperties", `{"unevaluatedProperties":false}`, obj},
		{"dependencies", `{` + draft7 + `"dependencies":{"a":{"properties":{"b":true}}}}`, obj},
		{"dependentSchemas", `{"dependentSchemas":{"a":{"properties":{"b":true}}}}`, obj},
		{"recursiveRef", `{"$schema":"https://json-schema.org/draft/2019-09/schema","$recursiveRef":"#/$defs/values","$defs":{"values":{"items":true}}}`, arr},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := compileForTest(t, `{"type":["array","object"]}`)
			child := compileForTest(t, test.schema)
			root.Extensions = []jsonschema.SchemaExt{
				extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
					ctx.AddErr(ctx.Validate(child, v, make([]string, 10000)))
				}),
				extFunc(func(*jsonschema.ValidatorContext, any) {
					t.Fatal("extension ran after depth limit")
				}),
			}
			var err *jsonschema.ValidationError
			if !errors.As(root.Validate(test.value), &err) || len(err.Causes) != 1 {
				t.Fatal("expected one terminal error")
			}
			cause := err.Causes[0]
			if _, ok := cause.ErrorKind.(*kind.DepthLimit); !ok || len(cause.InstanceLocation) != 10001 {
				t.Fatalf("got %T at depth %d", cause.ErrorKind, len(cause.InstanceLocation))
			}
		})
	}
}

func TestDepthLimitInNestedSchema(t *testing.T) {
	leaf := compileForTest(t, `true`)
	extension := extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		ctx.AddErr(ctx.Validate(leaf, nil, make([]string, 10001)))
	})
	for _, test := range []struct {
		name  string
		value any
	}{
		{"propertyNames", map[string]any{"key": 1}},
		{"contentSchema", "1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := compileRegressionSchema(t, `{"not":{
				"propertyNames":{"type":"string"},
				"contentMediaType":"application/json","contentSchema":{"type":"integer"}
			}}`)
			root.Not.PropertyNames.Extensions = []jsonschema.SchemaExt{extension}
			root.Not.ContentSchema.Extensions = []jsonschema.SchemaExt{extension}
			var err *jsonschema.ValidationError
			if !errors.As(root.Validate(test.value), &err) || len(err.Causes) != 1 {
				t.Fatal("expected a depth error through not")
			}
			cause := err.Causes[0]
			if _, ok := cause.ErrorKind.(*kind.DepthLimit); !ok || len(cause.InstanceLocation) != 10001 {
				t.Fatalf("got %T at depth %d", cause.ErrorKind, len(cause.InstanceLocation))
			}
		})
	}
}

func TestLargeNumberAlternatives(t *testing.T) {
	huge := json.Number("1e9999999")
	for _, test := range []struct {
		schema string
		value  any
		valid  bool
	}{
		{`{"if":{"minimum":1}}`, huge, true},
		{`{"if":{"minimum":1},"then":true,"else":true}`, huge, true},
		{`{"not":{"prefixItems":[{"minimum":1},false]}}`, []any{huge, 2}, true},
		{`{"not":{"prefixItems":[false,{"minimum":1}]}}`, []any{2, huge}, true},
		{`{"not":{"contains":{"minimum":1},"unevaluatedItems":false}}`, []any{huge, 2}, false},
		{`{"not":{"anyOf":[{"properties":{"a":{"minimum":1}}},true],"unevaluatedProperties":false}}`, map[string]any{"a": huge}, false},
		{`{"not":{"contains":{"minimum":1},"unevaluatedItems":false}}`, []any{huge, 2, 0}, true},
		{`{"not":{"anyOf":[{"properties":{"a":{"minimum":1}}},true],"unevaluatedProperties":false}}`, map[string]any{"a": huge, "b": 1}, true},
		{`{"not":{"allOf":[{"contains":{"minimum":1}}],"unevaluatedItems":false}}`, []any{huge, 2}, false},
		{`{"contains":{"minimum":1},"unevaluatedItems":true}`, []any{huge, 2}, true},
		{`{"contains":{"minimum":1},"unevaluatedItems":{"type":"number"}}`, []any{huge, 2}, true},
		{`{"anyOf":[{"properties":{"a":{"minimum":1}}},true],"unevaluatedProperties":true}`, map[string]any{"a": huge}, true},
		{`{"anyOf":[{"properties":{"a":{"minimum":1}}},true],"unevaluatedProperties":{"type":"number"}}`, map[string]any{"a": huge, "b": 1}, true},
		{`{"anyOf":[{"minimum":1},true]}`, huge, true},
		{`{"anyOf":[true,{"minimum":1}]}`, huge, true},
		{`{"not":{"anyOf":[{"minimum":1},false]}}`, huge, false},
		{`{"not":{"allOf":[{"minimum":1},false]}}`, huge, true},
		{`{"not":{"allOf":[{"minimum":1},true]}}`, huge, false},
		{`{"not":{"oneOf":[{"minimum":1},true,true]}}`, huge, true},
		{`{"oneOf":[true,{"minimum":1}]}`, huge, false},
		{`{"contains":{"minimum":1}}`, []any{huge, 2}, true},
		{`{"not":{"contains":{"minimum":1}}}`, []any{huge, 0}, false},
		{`{"contains":{"minimum":1},"maxContains":1}`, []any{huge, 2}, false},
		{`{"not":{"contains":{"minimum":1},"minContains":3}}`, []any{huge, 2}, true},
		{`{"not":{"contains":{"minimum":1},"maxContains":0}}`, []any{huge}, true},
	} {
		err := compileForTest(t, test.schema).Validate(test.value)
		if test.valid {
			if err != nil {
				t.Errorf("%s: %v", test.schema, err)
			}
			continue
		}
		var verr *jsonschema.ValidationError
		if !errors.As(err, &verr) || len(verr.Causes) != 1 {
			t.Errorf("%s: expected a numeric limit", test.schema)
		} else if _, ok := verr.Causes[0].ErrorKind.(*kind.LargeNumber); !ok {
			t.Errorf("%s: got %T, want LargeNumber", test.schema, verr.Causes[0].ErrorKind)
		}
	}
}

func TestLargeNumberSiblingMismatch(t *testing.T) {
	huge := json.Number("1e9999999")
	obj := map[string]any{"a": huge, "b": 2}
	root := compileForTest(t, `{"not":{"properties":{"a":{"minimum":1},"b":false}}}`)
	for i := 0; i < 200; i++ {
		if err := root.Validate(obj); err != nil {
			t.Fatalf("b always fails, regardless of which property is checked first: %v", err)
		}
	}
	delete(obj, "b")
	var err *jsonschema.ValidationError
	if !errors.As(root.Validate(obj), &err) || len(err.Causes) != 1 {
		t.Fatal("expected the unresolved comparison when there is no other mismatch")
	}
	if _, ok := err.Causes[0].ErrorKind.(*kind.LargeNumber); !ok {
		t.Fatalf("got %T, want LargeNumber", err.Causes[0].ErrorKind)
	}
}

func TestLargeNumberOutputLocations(t *testing.T) {
	huge := json.Number("1e9999999")
	for _, test := range []struct {
		name, schema      string
		value             any
		keyword, absolute string
	}{
		{"content", `{"properties":{"x":{"contentMediaType":"application/json","contentSchema":{"minimum":1}}}}`,
			string(huge), "/properties/x/contentSchema", ""},
		{"chained ref", `{"properties":{"x":{"$ref":"#/$defs/m"}},"$defs":{"m":{"$ref":"#/$defs/n"},"n":{"minimum":1}}}`,
			huge, "/properties/x/$ref/$ref", "https://example.com/schema.json#/$defs/n"},
		{"ref", `{"properties":{"x":{"$ref":"#/$defs/n"}},"$defs":{"n":{"minimum":1}}}`,
			huge, "/properties/x/$ref", "https://example.com/schema.json#/$defs/n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := compileRegressionSchema(t, test.schema)
			var err *jsonschema.ValidationError
			if !errors.As(root.Validate(map[string]any{"x": test.value}), &err) {
				t.Fatal("expected validation error")
			}
			output := err.BasicOutput().Errors
			if len(output) == 0 || output[0].InstanceLocation != "/x" ||
				output[0].KeywordLocation != test.keyword || output[0].AbsoluteKeywordLocation != test.absolute {
				t.Fatalf("wrong location: %+v", output)
			}
			if _, ok := output[len(output)-1].Error.Kind.(*kind.LargeNumber); !ok {
				t.Fatalf("missing numeric cause: %+v", output)
			}
		})
	}
}

func TestLargeNumberRecursiveReference(t *testing.T) {
	schema := compileRegressionSchema(t, `{"items":{"$ref":"#"},"minimum":1}`)
	const depth = 2400
	var value any = json.Number("1e9999999")
	for i := 0; i < depth; i++ {
		value = []any{value}
	}
	var err *jsonschema.ValidationError
	if !errors.As(schema.Validate(value), &err) || len(err.Causes) != 1 {
		t.Fatal("expected a numeric error")
	}
	ref := err.Causes[0]
	if _, ok := ref.ErrorKind.(*kind.Reference); !ok || len(ref.Causes) != 1 {
		t.Fatal("expected one reference to the numeric constraint")
	}
	cause := ref.Causes[0]
	if _, ok := cause.ErrorKind.(*kind.LargeNumber); !ok || len(cause.InstanceLocation) != depth {
		t.Fatalf("got %T at depth %d", cause.ErrorKind, len(cause.InstanceLocation))
	}
	out := err.BasicOutput().Errors
	if len(out) != 1 || out[0].KeywordLocation != "/items/$ref" ||
		out[0].AbsoluteKeywordLocation != schema.Location || out[0].InstanceLocation != strings.Repeat("/0", depth) {
		t.Fatal("missing recursive reference or numeric error location")
	}
}

func TestLargeNumberPossibleAnnotations(t *testing.T) {
	for _, test := range []struct {
		schema string
		array  bool
	}{
		{`{"not":{"anyOf":[{"properties":{"a":{"minimum":1},"b":true}},true],"unevaluatedProperties":false}}`, false},
		{`{"not":{"anyOf":[{"prefixItems":[{"minimum":1},true]},true],"unevaluatedItems":false}}`, true},
		{`{"not":{"anyOf":[{"$ref":"#/$defs/check"},true],"unevaluatedProperties":false},"$defs":{"check":{"properties":{"a":{"minimum":1},"b":true}}}}`, false},
	} {
		schema := compileForTest(t, test.schema)
		for _, n := range []json.Number{"1e9999999", "2", "0"} {
			var value any = map[string]any{"a": n, "b": 1}
			if test.array {
				value = []any{n, 1}
			}
			err := schema.Validate(value)
			if (err == nil) != (n == "0") {
				t.Errorf("%s with %s returned %v", test.schema, n, err)
			} else if n == "1e9999999" && !strings.Contains(err.Error(), "number too large") {
				t.Errorf("missing numeric error: %v", err)
			}
		}
	}
}

func TestLargeNumberMutualReferences(t *testing.T) {
	root := compileRegressionSchema(t, `{
		"$ref":"#/$defs/a",
		"$defs":{
			"a":{"items":{"$ref":"#/$defs/b"}},
			"b":{"items":{"$ref":"#/$defs/a"},"minimum":1}
		}
	}`)
	var value any = json.Number("1e9999999")
	for i := 1; i <= 5; i++ {
		value = []any{value}
		if i%2 == 0 {
			continue
		}
		var err *jsonschema.ValidationError
		if !errors.As(root.Validate(value), &err) {
			t.Fatal("expected numeric error")
		}
		out := err.BasicOutput().Errors
		if len(out) != 1 || out[0].KeywordLocation != "/$ref/items/$ref" ||
			out[0].AbsoluteKeywordLocation != root.Location+"/$defs/b" || out[0].InstanceLocation != strings.Repeat("/0", i) {
			t.Fatalf("depth %d: invalid reference path %+v", i, out)
		}
	}
}

func TestNotDoesNotContributeAnnotations(t *testing.T) {
	schema := compileForTest(t, `{"not":{
		"anyOf":[
			{"not":{"properties":{"a":{"minimum":1},"b":true}}},
			{"properties":{"a":true}}
		],
		"unevaluatedProperties":false
	}}`)
	// Only the second arm can mark properties. It never evaluates b, so the
	// inner schema fails regardless of the numeric comparison.
	for _, n := range []json.Number{"1e9999999", "2", "0"} {
		if err := schema.Validate(map[string]any{"a": n, "b": 1}); err != nil {
			t.Errorf("a=%s: %v", n, err)
		}
	}
}
