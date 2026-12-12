package jsonschema_test

import (
	"errors"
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
