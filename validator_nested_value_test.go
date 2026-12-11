package jsonschema_test

import (
	"strings"
	"testing"

	"github.com/pb33f/jsonschema/v6"
)

// nestedCheck validates the value at a fixed path below the current value, through ValidatorContext.Validate with a
// multi-segment path.
type nestedCheck struct {
	path []string
	sch  *jsonschema.Schema
}

func (n *nestedCheck) Validate(ctx *jsonschema.ValidatorContext, v any) {
	for _, tok := range n.path {
		obj, ok := v.(map[string]any)
		if !ok {
			return
		}
		if v, ok = obj[tok]; !ok {
			return
		}
	}
	if err := ctx.Validate(n.sch, v, n.path); err != nil {
		ctx.AddErr(err)
	}
}

func nestedCheckVocab(t *testing.T) *jsonschema.Vocabulary {
	t.Helper()
	url := "http://example.com/meta/nested-check"
	meta, err := jsonschema.UnmarshalJSON(strings.NewReader(`{"properties": {"nestedCheck": {"type": "object"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(url, meta); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	return &jsonschema.Vocabulary{
		URL:    url,
		Schema: sch,
		Compile: func(ctx *jsonschema.CompilerContext, obj map[string]any) (jsonschema.SchemaExt, error) {
			if _, ok := obj["nestedCheck"]; !ok {
				return nil, nil
			}
			return &nestedCheck{path: []string{"a", "b"}, sch: ctx.Enqueue([]string{"nestedCheck"})}, nil
		},
	}
}

// An extension that validates a nested value by a path reports errors at that value's location, and passes
// valid values.
func TestValidate_ExtensionValidatesNestedValueByPath(t *testing.T) {
	c := jsonschema.NewCompiler()
	c.AssertVocabs()
	c.RegisterVocabulary(nestedCheckVocab(t))
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(`{"nestedCheck": {"type": "integer"}}`))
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

	if err := sch.Validate(map[string]any{"a": map[string]any{"b": 1}}); err != nil {
		t.Fatalf("valid nested value failed: %v", err)
	}
	err = sch.Validate(map[string]any{"a": map[string]any{"b": "x"}})
	if err == nil {
		t.Fatal("invalid nested value passed")
	}
	if !strings.Contains(err.Error(), "at '/a/b'") {
		t.Fatalf("error is not at the nested value: %v", err)
	}
}
