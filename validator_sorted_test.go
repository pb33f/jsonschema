package jsonschema_test

import (
	"strings"
	"testing"
)

// Additional property names are listed in sorted order, so the same instance always gives the same message.
func TestValidate_AdditionalPropertiesAreSorted(t *testing.T) {
	sch := compileForTest(t, `{"properties": {"a": true}, "additionalProperties": false}`)
	instance := map[string]any{"a": 1, "zeta": 1, "beta": 1, "mid": 1, "alpha": 1}
	for i := 0; i < 20; i++ {
		err := sch.Validate(instance)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), "'alpha', 'beta', 'mid', 'zeta'") {
			t.Fatalf("names not sorted: %v", err)
		}
	}
}
