package jsonschema_test

import (
	"bytes"
	"encoding/json"
	"path"
	"testing"

	"github.com/pb33f/jsonschema/v6"
)

// The unified suite dropped output-tests. Keep the fixtures from 83e866b
// so both supported output drafts still exercise the serialized result.
func TestOutputSuites(t *testing.T) {
	for _, version := range []string{"2019-09", "2020-12"} {
		dir := path.Join("testdata/output-tests", "draft"+version)
		var outputSchema any
		readFixture(t, path.Join(dir, "output-schema.json"), &outputSchema)
		for _, name := range []string{"escape", "general", "type", "readOnly"} {
			t.Run(version+"/"+name, func(t *testing.T) {
				var groups []struct {
					Schema any
					Tests  []struct {
						Data   any
						Output struct{ Basic any }
					}
				}
				readFixture(t, path.Join(dir, "content", name+".json"), &groups)
				if len(groups) == 0 {
					t.Fatal("missing output group")
				}
				for _, group := range groups {
					c := jsonschema.NewCompiler()
					schema := compileOutputFixture(t, c, "https://example.org/schema", group.Schema)
					if err := c.AddResource("https://json-schema.org/draft/"+version+"/output/schema", outputSchema); err != nil {
						t.Fatal(err)
					}
					if len(group.Tests) == 0 {
						t.Fatal("missing output case")
					}
					for _, test := range group.Tests {
						err := schema.Validate(test.Data)
						// Successful validations have no ValidationError or annotation output.
						if name == "readOnly" {
							if err != nil {
								t.Fatal(err)
							}
							continue
						}
						verr, ok := err.(*jsonschema.ValidationError)
						if !ok {
							t.Fatalf("expected validation failure, got %v", err)
						}
						expected := compileOutputFixture(t, c, "https://example.org/basic", test.Output.Basic)
						data, err := json.Marshal(verr.BasicOutput())
						if err != nil {
							t.Fatal(err)
						}
						instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
						if err != nil {
							t.Fatal(err)
						}
						if err := expected.Validate(instance); err != nil {
							t.Fatalf("basic output %s: %v", data, err)
						}
					}
				}
			})
		}
	}
}

func compileOutputFixture(t *testing.T, c *jsonschema.Compiler, url string, doc any) *jsonschema.Schema {
	t.Helper()
	if err := c.AddResource(url, doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(url)
	if err != nil {
		t.Fatal(err)
	}
	return sch
}
