package jsonschema

import (
	"encoding/json"
	"hash/maphash"
	"math"
	"testing"

	"github.com/pb33f/jsonschema/v6/kind"
)

func TestQuote(t *testing.T) {
	tests := []struct{ input, want string }{
		{`abc"def'ghi`, `'abc"def\'ghi'`},
	}
	for _, test := range tests {
		got := quote(test.input)
		if got != test.want {
			t.Errorf("quote(%q): got %q, want %q", test.input, got, test.want)
		}
	}
}

func TestFragment(t *testing.T) {
	tests := []struct {
		input string
		want  any
	}{
		{"#", jsonPointer("")},
		{"#/a/b", jsonPointer("/a/b")},
		{"#abcd", anchor("abcd")},
		{"#%61%62%63%64", anchor("abcd")},
		{"#%2F%61%62%63%64%2fef", jsonPointer("/abcd/ef")}, // '/' is enchoded
		{"#abcd+ef", anchor("abcd+ef")},                    // '+' should not traslate to space
	}
	for _, test := range tests {
		_, frag, err := splitFragment(test.input)
		if err != nil {
			t.Errorf("splitFragment(%q): %v", test.input, err)
			continue
		}
		got := frag.convert()
		if got != test.want {
			t.Errorf("splitFragment(%q): got %q, want %q", test.input, got, test.want)
		}
	}
}

func TestUnescape(t *testing.T) {
	tests := []struct {
		input, want string
		ok          bool
	}{
		{"bar~0", "bar~", true},
		{"bar~1", "bar/", true},
		{"bar~01", "bar~1", true},
		{"bar~", "", false},
		{"bar~~", "", false},
	}
	for _, test := range tests {
		got, ok := unescape(test.input)
		if ok != test.ok {
			t.Errorf("unescape(%q).ok: got %v, want %v", test.input, ok, test.ok)
			continue
		}
		if got != test.want {
			t.Errorf("unescape(%q): got %q, want %q", test.input, got, test.want)
		}
	}
}

func TestIsInteger(t *testing.T) {
	for _, v := range []any{uint64(math.MaxUint64), float32(-2), 42.0, json.Number("1.2e1")} {
		if !isInteger(v) {
			t.Errorf("%T(%v) must be an integer", v, v)
		}
	}
	for _, v := range []any{float32(-0.25), 0.5, math.NaN(), math.Inf(1), float32(math.Inf(-1)), json.Number("1e-2"), nil} {
		if isInteger(v) {
			t.Errorf("%T(%v) must not be an integer", v, v)
		}
	}
}

func TestEquals(t *testing.T) {
	tests := []struct {
		v1, v2 any
		want   bool
	}{
		{1.0, 1, true},
		{-1.0, -1, true},
		{json.Number("1"), "1", false},
		{map[string]any{"n": json.Number("1e9999999"), "id": "A"}, map[string]any{"n": 0, "id": "B"}, false},
	}
	for _, test := range tests {
		got, k := equals(test.v1, test.v2)
		if k != nil {
			t.Error("got error:", k)
			continue
		}
		if got != test.want {
			t.Errorf("equals(%v, %v): got %v, want %v", test.v1, test.v2, got, test.want)
		}
	}
}

func TestEqualsLargeNumber(t *testing.T) {
	large := json.Number("1e9999999")
	for _, pair := range [][2]any{{0, large}, {large, 0}, {map[string]any{"n": large}, map[string]any{"n": 0}}} {
		equal, err := equals(pair[0], pair[1])
		if _, ok := err.(*kind.LargeNumber); !ok || equal {
			t.Errorf("equals(%v, %v) = %v, %T, want false, LargeNumber", pair[0], pair[1], equal, err)
		}
	}
}

func TestDuplicatesNumericRange(t *testing.T) {
	for _, number := range []any{math.NaN(), math.Inf(-1), float32(math.Inf(1)), json.Number("1E9999999")} {
		items := []any{[]any{"A", 1}, []any{"B", number}}
		if _, _, err := duplicates(items); err == nil {
			t.Errorf("expected an error for %v", number)
		}
	}
	for _, number := range []any{float64(1), float32(1), json.Number("1"), json.Number("1e0")} {
		items := []any{map[string]any{"n": 1}, map[string]any{"n": number}}
		if i, j, err := duplicates(items); err != nil || i != 0 || j != 1 {
			t.Errorf("missed equal numeric values 1 and %T(%v)", number, number)
		}
	}
}

func TestHashEquals(t *testing.T) {
	tests := []struct {
		v1, v2 any
		want   bool
	}{
		{1.0, 1, true},
		{-1.0, -1, true},
	}
	hash := new(maphash.Hash)
	for _, test := range tests {
		hash.Reset()
		writeHash(test.v1, hash)
		h1 := hash.Sum64()
		hash.Reset()
		writeHash(test.v2, hash)
		h2 := hash.Sum64()
		got := h1 == h2
		if got != test.want {
			t.Errorf("hashEquals(%v, %v): got %v, want %v", test.v1, test.v2, got, test.want)
		}
	}
}
