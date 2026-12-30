package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Check the subset used by the invoice fixtures, including nested items and local refs.
type fixtureSchema struct {
	Ref        string `yaml:"$ref"`
	Type       string
	Required   []string
	Properties map[string]fixtureSchema
	Items      *fixtureSchema
	Enum       []string
}

func (s fixtureSchema) check(t *testing.T, schemas map[string]yaml.Node, path string, value any) {
	t.Helper()
	if s.Ref != "" {
		name, ok := strings.CutPrefix(s.Ref, "#/components/schemas/")
		node, exists := schemas[name]
		if !ok || !exists {
			t.Fatalf("%s: unresolved %s", path, s.Ref)
		}
		s = fixtureSchema{}
		if err := node.Decode(&s); err != nil {
			t.Fatal(err)
		}
	}
	switch v := value.(type) {
	case map[string]any:
		if s.Type == "object" {
			for _, key := range s.Required {
				if _, ok := v[key]; !ok {
					t.Errorf("%s: missing %s", path, key)
				}
			}
			for k, item := range v {
				s.Properties[k].check(t, schemas, path+"."+k, item)
			}
			return
		}
	case []any:
		if s.Type == "array" && s.Items != nil {
			for i, item := range v {
				s.Items.check(t, schemas, fmt.Sprintf("%s[%d]", path, i), item)
			}
			return
		}
	case string:
		if s.Type == "string" && (len(s.Enum) == 0 || slices.Contains(s.Enum, v)) {
			return
		}
	case float64:
		if s.Type == "number" || (s.Type == "integer" && math.Trunc(v) == v) {
			return
		}
	case bool:
		if s.Type == "boolean" {
			return
		}
	}
	t.Errorf("%s: got %T, expected type %q, enum %v", path, value, s.Type, s.Enum)
}

func TestInvoiceFixtures_MatchEmbeddedSpec(t *testing.T) {
	type body struct {
		Content map[string]struct{ Schema fixtureSchema }
	}
	var doc struct {
		Paths map[string]struct {
			Get  struct{ Responses map[string]body }
			Post struct {
				RequestBody struct {
					Ref string `yaml:"$ref"`
				} `yaml:"requestBody"`
			}
		}
		Components struct {
			Schemas       map[string]yaml.Node
			RequestBodies map[string]body `yaml:"requestBodies"`
		}
	}
	if err := yaml.Unmarshal(embeddedInvoiceSpec, &doc); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"billing_get.json":            "/billings/{billing_id}",
		"billings_list.json":          "/billings",
		"create_billing_request.json": "/invoice_template_billings",
		"partner_get.json":            "/partners/{partner_id}",
		"department_get.json":         "/partners/{partner_id}/departments/{department_id}",
		"item_get.json":               "/items/{item_id}",
	}
	const dir = "internal/api/testdata"
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(paths) != len(files) {
		t.Fatalf("expected %d mapped invoice fixtures, got %v (%v)", len(files), paths, err)
	}
	for file, path := range files {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			var value any
			if err := json.Unmarshal(data, &value); err != nil {
				t.Fatal(err)
			}
			op := doc.Paths[path]
			b := op.Get.Responses["200"]
			if file == "create_billing_request.json" {
				name := strings.TrimPrefix(op.Post.RequestBody.Ref, "#/components/requestBodies/")
				b = doc.Components.RequestBodies[name]
			}
			b.Content["application/json"].Schema.check(t, doc.Components.Schemas, file, value)
		})
	}
}
