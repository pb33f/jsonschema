package jsonschema

import (
	"strings"
	"testing"
)

func TestUnmarshalJSON(t *testing.T) {
	tests := []struct {
		input string
		valid bool
	}{
		{"{", false},
		{"{}", true},
		{"{}A", false},
		{"{}{}", false},
	}

	for _, test := range tests {
		_, err := UnmarshalJSON(strings.NewReader(test.input))
		if valid := err == nil; valid != test.valid {
			if err != nil {
				t.Log(err)
				t.Errorf("UnmarshalJSON(%q) valid: got %v, want %v", test.input, valid, test.valid)
			}
		}
	}
}

func TestIsMeta(t *testing.T) {
	tests := []struct {
		url  string
		meta bool
	}{
		{"http://json-schema.org/draft-07/schema", true},
		{"https://json-schema.org/draft/2020-12/schema", true},
		{"https://json-schema.org/draft-99/schema", false},
		{"https://example.com/schema.json", false},
	}
	for _, test := range tests {
		if got := isMeta(test.url); got != test.meta {
			t.Errorf("isMeta(%q) = %v, want %v", test.url, got, test.meta)
		}
	}
}
