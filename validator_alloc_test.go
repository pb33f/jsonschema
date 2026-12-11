package jsonschema_test

import (
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/pb33f/jsonschema/v6"
)

func compileForTest(t *testing.T, schema string) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(schema))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("schema.json", doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// Validations of one schema share the empty evaluation record; running them at once must not race.
func TestValidate_ConcurrentValidationsShareNoState(t *testing.T) {
	sch := compileForTest(t, `{
		"type": "object",
		"properties": {"a": {"type": "string"}, "b": {"type": "array", "items": {"type": "integer"}}},
		"unevaluatedProperties": false
	}`)
	valid := map[string]any{"a": "x", "b": []any{1, 2}}
	invalid := map[string]any{"a": 1, "c": true}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := sch.Validate(valid); err != nil {
				t.Error(err)
			}
			if err := sch.Validate(invalid); err == nil {
				t.Error("invalid instance passed")
			}
		}()
	}
	wg.Wait()
}

// A caller that edits PatternProperties after compiling still gets those patterns applied.
func TestValidate_EditedPatternPropertiesAreUsed(t *testing.T) {
	sch := compileForTest(t, `{"patternProperties": {"^x-": {"type": "string"}}}`)
	if err := sch.Validate(map[string]any{"y-1": 1}); err != nil {
		t.Fatalf("no pattern matches y-1 yet: %v", err)
	}
	strSchema := compileForTest(t, `{"type": "string"}`)
	sch.PatternProperties[regexpOf(t, "^y-")] = strSchema
	if err := sch.Validate(map[string]any{"y-1": 1}); err == nil {
		t.Fatal("the added pattern was not applied")
	}
}

func regexpOf(t *testing.T, expr string) jsonschema.Regexp {
	t.Helper()
	re, err := regexp.Compile(expr)
	if err != nil {
		t.Fatal(err)
	}
	return re
}
