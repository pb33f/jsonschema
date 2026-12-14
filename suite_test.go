package jsonschema_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pb33f/jsonschema/v6"
)

func TestValidator(t *testing.T) {
	dirs := map[string]map[string]map[string][]string{
		"./testdata/JSON-Schema-Test-Suite/validation/tests": {
			"format-idn-email.json":    nil,
			"format-idn-hostname.json": nil,
			"format-hostname.json": {
				"validation of A-label (punycode) host names": nil, // punycode validation not implemented
				"validation of host names without IDNA rules": nil, // draft 4, 6 also use IDNA rules
			},
		},
		"./testdata/JSON-Schema-Test-Suite/validation/tests/optional": {
			"zero-terminated-floats.json": nil,
			"ecmascript-regex.json":       nil,
			"format-regex.json":           nil,
		},
		"./testdata/Extra-Test-Suite":          nil,
		"./testdata/Extra-Test-Suite/optional": nil,
	}

	for dir, skip := range dirs {
		t.Run(dir, func(t *testing.T) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, entry := range entries {
				if entry.IsDir() || path.Ext(entry.Name()) != ".json" {
					continue
				}
				groups, ok := skip[entry.Name()]
				if ok && len(groups) == 0 {
					continue
				}
				count += testValidationFile(t, path.Join(dir, entry.Name()), groups)
			}
			if count == 0 {
				t.Fatal("no validation cases executed")
			}
			t.Logf("%d validation cases", count)
		})
	}
}

// UseNumber keeps large exponents intact until the validator reads them.
func readFixture(t *testing.T, file string, dst any) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
}

// The suite lists ordered draft bounds. The first bound at or above the
// selected draft decides the result, or the last bound if all are lower.
func compatibleDraft(t *testing.T, bounds string, draft int) bool {
	t.Helper()
	valid := true
	for bounds != "" {
		var term string
		term, bounds, _ = strings.Cut(bounds, ",")
		digits := strings.TrimLeft(term, "<=")
		version, err := strconv.Atoi(digits)
		if err != nil {
			t.Fatalf("invalid compatibility constraint %q", term)
		}
		switch strings.TrimSuffix(term, digits) {
		case "":
			valid = draft >= version
		case "<=":
			valid = draft <= version
		case "=":
			valid = draft == version
		default:
			t.Fatalf("invalid compatibility operator in %q", term)
		}
		if draft <= version {
			break
		}
	}
	return valid
}

func testValidationFile(t *testing.T, file string, skip map[string][]string) int {
	var suite struct {
		Tests []struct {
			Description     string
			Compatibility   string
			Tags            []string
			Schema          any
			ExternalSchemas map[string]any
			Tests           []struct {
				Description string
				Data        any
				Valid       bool
				Errors      []string
			}
		}
	}
	readFixture(t, file, &suite)
	if len(suite.Tests) == 0 {
		t.Fatalf("%s: no test groups", file)
	}
	const url = "http://testsuites.com/schema.json"
	count := 0
	for _, group := range suite.Tests {
		excluded, ok := skip[group.Description]
		if ok && len(excluded) == 0 {
			continue
		}
		for _, draft := range []struct {
			version int
			draft   *jsonschema.Draft
		}{
			{4, jsonschema.Draft4}, {6, jsonschema.Draft6}, {7, jsonschema.Draft7},
			{2019, jsonschema.Draft2019}, {2020, jsonschema.Draft2020},
		} {
			if !compatibleDraft(t, group.Compatibility, draft.version) {
				continue
			}
			if draft.version < 2019 && slices.Contains(group.Tags, "format-annotation") {
				continue
			}
			c := jsonschema.NewCompiler()
			c.DefaultDraft(draft.draft)
			if slices.Contains(group.Tags, "format-assertion") {
				c.AssertFormat()
			}
			if strings.HasSuffix(path.Dir(file), "/optional") {
				c.AssertContent()
			}
			if err := c.AddResource(url, group.Schema); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			for name, resource := range group.ExternalSchemas {
				if err := c.AddResource(name, resource); err != nil {
					t.Fatalf("%s: %v", file, err)
				}
			}
			sch, err := c.Compile(url)
			if err != nil {
				t.Fatalf("%s draft %d %s: %v", file, draft.version, group.Description, err)
			}
			for _, test := range group.Tests {
				if slices.Contains(excluded, test.Description) {
					continue
				}
				count++
				err := sch.Validate(test.Data)
				if (err == nil) != test.Valid {
					t.Errorf("%s draft %d %s / %s: want valid=%t, got %#v", file, draft.version, group.Description, test.Description, test.Valid, err)
					continue
				}
				if err == nil {
					continue
				}
				// Exercise both output formats for every negative fixture.
				verr := err.(*jsonschema.ValidationError)
				for _, output := range []*jsonschema.OutputUnit{verr.BasicOutput(), verr.DetailedOutput()} {
					if _, err := json.Marshal(output); err != nil {
						t.Fatalf("%s draft %d %s: %v", file, draft.version, test.Description, err)
					}
				}
				for _, want := range test.Errors {
					if got := fmt.Sprintf("%#v", err); !strings.Contains(got, want) {
						t.Errorf("%s draft %d %s / %s: want %q in %s", file, draft.version, group.Description, test.Description, want, got)
					}
				}
			}
		}
	}
	return count
}
