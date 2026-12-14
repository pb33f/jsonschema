package jsonschema_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pb33f/jsonschema/v6"
	"github.com/pb33f/jsonschema/v6/kind"
)

// extFunc is a schema extension made from a function.
type extFunc func(ctx *jsonschema.ValidatorContext, v any)

func (f extFunc) Validate(ctx *jsonschema.ValidatorContext, v any) { f(ctx, v) }

// Replacing the schema of an existing pattern keeps the map length, and the new schema must apply.
func TestValidate_ReplacedPatternSchemaIsUsed(t *testing.T) {
	sch := compileForTest(t, `{"patternProperties": {"^x": {"type": "string"}}}`)
	boolSchema := compileForTest(t, `{"type": "boolean"}`)
	for re := range sch.PatternProperties {
		sch.PatternProperties[re] = boolSchema
	}
	if err := sch.Validate(map[string]any{"x1": "s"}); err == nil {
		t.Fatal("a string passed the replaced boolean pattern")
	}
	if err := sch.Validate(map[string]any{"x1": true}); err != nil {
		t.Fatalf("a boolean failed the replaced boolean pattern: %v", err)
	}
}

// Deleting one pattern and adding another keeps the map length, and only the new pattern must apply.
func TestValidate_SwappedPatternIsUsed(t *testing.T) {
	sch := compileForTest(t, `{"patternProperties": {"^x": {"type": "string"}}}`)
	for re := range sch.PatternProperties {
		delete(sch.PatternProperties, re)
	}
	sch.PatternProperties[regexpOf(t, "^y")] = compileForTest(t, `{"type": "string"}`)
	if err := sch.Validate(map[string]any{"x1": 1}); err != nil {
		t.Fatalf("the deleted pattern still applies: %v", err)
	}
	if err := sch.Validate(map[string]any{"y1": 1}); err == nil {
		t.Fatal("the added pattern was not applied")
	}
}

// An extension of a child schema can call Validate through its parent's context. That sibling check must not
// replace the child's scope, so a recursive visit to the child is still found as a cycle.
func TestValidate_ParentContextKeepsChildScope(t *testing.T) {
	root := compileForTest(t, `{"minLength": 0}`)
	child := compileForTest(t, `{"minLength": 0}`)
	sibling := compileForTest(t, `{"type": "string"}`)

	// Extension schemas can have unrelated resource locations.
	root.Location = "https://example.com/longer/root/schema.json"
	child.Location = "urn:child"
	var parentCtx *jsonschema.ValidatorContext
	var childErr error
	entries := 0
	root.Extensions = append(root.Extensions, extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		parentCtx = ctx
		_ = ctx.Validate(child, v, nil)
	}))
	child.Extensions = append(child.Extensions, extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		entries++
		if entries > 2 {
			return
		}
		_ = parentCtx.Validate(sibling, v, nil)
		childErr = ctx.Validate(child, v, nil)
	}))

	if err := root.Validate("x"); err != nil {
		t.Fatal(err)
	}
	if entries != 1 {
		t.Fatalf("the child was entered %d times; want 1", entries)
	}
	var verr *jsonschema.ValidationError
	if !errors.As(childErr, &verr) {
		t.Fatalf("want a reference cycle error, got %v", childErr)
	}
	if _, ok := verr.ErrorKind.(*kind.RefCycle); !ok {
		t.Fatalf("want a reference cycle error, got %v", childErr)
	}
}

// An extension can run independent checks at the same time from one context.
func TestValidate_ExtensionChecksRunConcurrently(t *testing.T) {
	root := compileForTest(t, `{"minLength": 0}`)
	str := compileForTest(t, `{"type": "string"}`)
	short := compileForTest(t, `{"maxLength": 3}`)
	root.Extensions = append(root.Extensions, extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		checks := []struct {
			sch   *jsonschema.Schema
			vpath []string
		}{{str, nil}, {short, nil}, {str, []string{"self"}}, {short, []string{"self"}}}
		errs := make([]error, len(checks))
		var wg sync.WaitGroup
		for i, check := range checks {
			wg.Add(1)
			go func(i int, sch *jsonschema.Schema, vpath []string) {
				defer wg.Done()
				errs[i] = ctx.Validate(sch, v, vpath)
			}(i, check.sch, check.vpath)
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				ctx.AddErr(err)
			}
		}
	}))

	if err := root.Validate("abc"); err != nil {
		t.Fatalf("valid value failed: %v", err)
	}
	err := root.Validate("abcdef")
	if err == nil || !strings.Contains(err.Error(), "maxLength") {
		t.Fatalf("want a maxLength error, got %v", err)
	}
}

func TestValidate_CollectErrorsWhileCheckingAnotherProperty(t *testing.T) {
	root := compileForTest(t, `{"type":"object"}`)
	str := compileForTest(t, `{"type":"string"}`)
	root.Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		obj := v.(map[string]any)
		first := ctx.Validate(str, obj["first"], []string{"first"})
		done := make(chan error)
		go func() {
			done <- ctx.Validate(str, obj["second"], []string{"second"})
		}()
		if first != nil {
			ctx.AddErr(first)
		}
		if second := <-done; second != nil {
			ctx.AddErr(second)
		}
	})}

	err := root.Validate(map[string]any{"first": 1, "second": "valid"})
	if err == nil || !strings.Contains(err.Error(), "/first") {
		t.Fatalf("expected an error on /first, got %v", err)
	}
}

func TestValidate_ConcurrentExtensionAnnotations(t *testing.T) {
	root := compileForTest(t, `{"unevaluatedProperties":false}`)
	a := compileForTest(t, `{"properties":{"a":true}}`)
	b := compileForTest(t, `{"properties":{"b":true}}`)
	root.Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		done := make(chan error)
		go func() { done <- ctx.Validate(a, v, nil) }()
		if err := ctx.Validate(b, v, nil); err != nil {
			ctx.AddErr(err)
		}
		if err := <-done; err != nil {
			ctx.AddErr(err)
		}
	})}
	if err := root.Validate(map[string]any{"a": 1, "b": 2}); err != nil {
		t.Fatal(err)
	}
	if err := root.Validate(map[string]any{"a": 1, "b": 2, "extra": 3}); err == nil {
		t.Fatal("an unevaluated property passed validation")
	}
}

// In boolean mode, as under not, an object with extra properties is still invalid.
func TestValidate_AdditionalPropertiesUnderNot(t *testing.T) {
	sch := compileForTest(t, `{"not": {"properties": {"a": true}, "additionalProperties": false}}`)
	if err := sch.Validate(map[string]any{"a": 1, "b": 1, "c": 1}); err != nil {
		t.Fatalf("extra properties must fail the inner schema: %v", err)
	}
	if err := sch.Validate(map[string]any{"a": 1}); err == nil {
		t.Fatal("an object without extra properties passed not")
	}
}

// A helper written for v6 can receive the context by value.
func TestValidate_ContextCopiesShareErrors(t *testing.T) {
	requireID := func(ctx jsonschema.ValidatorContext, obj map[string]any) {
		if _, ok := obj["id"]; !ok {
			ctx.AddError(&kind.Required{Missing: []string{"id"}})
		}
	}
	sch := compileForTest(t, `{"type":"object"}`)
	sch.Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		requireID(*ctx, v.(map[string]any))
	})}
	if err := sch.Validate(map[string]any{"id": 1}); err != nil {
		t.Fatal(err)
	}
	var err *jsonschema.ValidationError
	if !errors.As(sch.Validate(map[string]any{}), &err) || len(err.Causes) != 1 {
		t.Fatalf("missing id should produce one error, got %v", err)
	}
	required, ok := err.Causes[0].ErrorKind.(*kind.Required)
	if !ok || !slices.Equal(required.Missing, []string{"id"}) {
		t.Fatalf("expected missing id, got %v", err)
	}
}

func TestValidate_ConcurrentContextCopies(t *testing.T) {
	root := compileForTest(t, `{"unevaluatedProperties":false,"unevaluatedItems":false}`)
	root.Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		var wg sync.WaitGroup
		for i, key := range []string{"id", "name"} {
			wg.Add(1)
			go func(c jsonschema.ValidatorContext, i int, key string) {
				defer wg.Done()
				c.EvaluatedProp(key)
				c.EvaluatedItem(i)
				if _, ok := v.(string); ok {
					c.AddErrors(nil, &kind.Required{Missing: []string{key}})
				}
			}(*ctx, i, key)
		}
		wg.Wait()
	})}
	for _, v := range []any{map[string]any{"id": 1, "name": "n"}, []any{1, "n"}} {
		if err := root.Validate(v); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []any{map[string]any{"extra": 1}, []any{1, "n", "extra"}} {
		if err := root.Validate(v); err == nil {
			t.Fatalf("unexpected success for %v", v)
		}
	}
	var err *jsonschema.ValidationError
	if !errors.As(root.Validate("invalid"), &err) || len(err.Causes) != 2 {
		t.Fatalf("expected two reported errors, got %v", err)
	}
}

// Alternate built-in traversal with same-value and multi-token extension calls.
func TestValidate_ExtensionPathSegments(t *testing.T) {
	root := compileForTest(t, `{"properties":{"data":{"type":"object"}}}`)
	item := compileForTest(t, `{"properties":{"name":{"type":"string"}}}`)
	check := compileForTest(t, `{"minLength":3}`)
	want := []string{"data", "rows", "0", "name"}
	root.Properties["data"].Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		path := []string{"rows", "0"}
		row := v.(map[string]any)["rows"].([]any)[0]
		err := ctx.Validate(item, row, path)
		path[0] = "reused"
		ctx.AddErr(err)
	})}
	item.Properties["name"].Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		path := ctx.ValueLocation()
		if !slices.Equal(path, want) {
			t.Fatalf("got path %v, want %v", path, want)
		}
		path[0] = "local"
		ctx.AddErr(ctx.Validate(check, v, nil))
	})}
	instance := map[string]any{"data": map[string]any{"rows": []any{map[string]any{"name": "x"}}}}
	var err *jsonschema.ValidationError
	if !errors.As(root.Validate(instance), &err) || len(err.Causes) != 1 || !slices.Equal(err.Causes[0].InstanceLocation, want) {
		t.Fatalf("wrong nested error location: %v", err)
	}
}

func TestValidate_ExtensionPathDepthLimit(t *testing.T) {
	root := compileForTest(t, `{"type":"object"}`)
	leaf := compileForTest(t, `true`)
	root.Extensions = []jsonschema.SchemaExt{extFunc(func(ctx *jsonschema.ValidatorContext, v any) {
		path := make([]string, 10001)
		if err := ctx.Validate(leaf, nil, path[:10000]); err != nil {
			t.Fatalf("at limit: %v", err)
		}
		ctx.AddErr(ctx.Validate(leaf, nil, path))
	})}
	var err *jsonschema.ValidationError
	if !errors.As(root.Validate(map[string]any{}), &err) || len(err.Causes) != 1 {
		t.Fatalf("expected depth error, got %v", err)
	}
	if _, ok := err.Causes[0].ErrorKind.(*kind.DepthLimit); !ok || len(err.Causes[0].InstanceLocation) != 10001 {
		t.Fatal("expected an over-limit path at depth 10001")
	}
}
