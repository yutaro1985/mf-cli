package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/beatinaniwa/mf-cli/internal/schema"
	"gopkg.in/yaml.v3"
)

func TestEmbeddedSpec_UpstreamDigest(t *testing.T) {
	for api, data := range map[string][]byte{"accounting": embeddedAccountingSpec, "invoice": embeddedInvoiceSpec} {
		lines := bytes.SplitN(data, []byte("\n"), 6)
		if len(lines) != 6 || !bytes.HasPrefix(lines[5], []byte("openapi:")) {
			t.Errorf("%s: expected five provenance lines followed by the upstream YAML", api)
			continue
		}
		want := fmt.Sprintf("# Upstream SHA-256: %x", sha256.Sum256(lines[5]))
		if string(lines[3]) != want {
			t.Errorf("%s: %s, computed %s", api, lines[3], want)
		}
	}
}

func TestEmbeddedSpec_InvoiceOperationNames(t *testing.T) {
	s, err := schema.NewInvoice(embeddedInvoiceSpec)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ resource, path, name string }{
		{"invoices", "/billings", "get-billings"},
		{"invoice-departments", "/partners/{partner_id}/departments/{department_id}", "get-partners-partner_id-departments-id"},
		{"invoice-quotes", "/quotes", "getQuotes"},
	} {
		info, err := s.Describe(tc.resource)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		for _, op := range info.Operations {
			if op.Method == "GET" && op.Path == tc.path {
				got = op.Name
			}
		}
		if got != tc.name {
			t.Errorf("GET %s: name = %q, want %q", tc.path, got, tc.name)
		}
	}
}

func TestEmbeddedSpec_DescribeCoverage(t *testing.T) {
	for _, tc := range []struct {
		api   string
		spec  []byte
		parse func([]byte) (*schema.Schema, error)
	}{
		{"accounting", embeddedAccountingSpec, schema.NewAccounting},
		{"invoice", embeddedInvoiceSpec, schema.NewInvoice},
	} {
		t.Run(tc.api, func(t *testing.T) {
			var doc struct {
				Paths map[string]map[string]yaml.Node
			}
			if err := yaml.Unmarshal(tc.spec, &doc); err != nil {
				t.Fatal(err)
			}
			s, err := tc.parse(tc.spec)
			if err != nil {
				t.Fatal(err)
			}
			seen := make(map[string]string)
			for _, resource := range s.ListResources() {
				info, err := s.Describe(resource)
				if err != nil {
					t.Fatal(err)
				}
				for _, op := range info.Operations {
					key := op.Method + " " + op.Path
					if prev, ok := seen[key]; ok {
						t.Errorf("%s described by both %s and %s", key, prev, resource)
					}
					seen[key] = resource
				}
			}
			for path, item := range doc.Paths {
				for _, method := range []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"} {
					if _, ok := item[method]; !ok {
						continue
					}
					key := strings.ToUpper(method) + " " + path
					if _, ok := seen[key]; !ok {
						t.Errorf("missing from describe: %s", key)
					}
				}
			}
		})
	}
}
