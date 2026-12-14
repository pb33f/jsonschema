package jsonschema_test

import (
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
	if cause.SchemaURL != sch.Items2020.Location || len(cause.InstanceLocation) != 10001 {
		t.Fatalf("unexpected schema %q at depth %d", cause.SchemaURL, len(cause.InstanceLocation))
	}
}
