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
	for _, tc := range []struct{ resource, method, path, name string }{
		{"invoices", "GET", "/billings", "get-billings"},
		{"invoices", "POST", "/invoice_template_billings", "post-invoice-template-billings"},
		{"invoices", "GET", "/billings/{billing_id}", "get-billings-id"},
		{"invoices", "PUT", "/billings/{billing_id}", "put-billings-id"},
		{"invoices", "DELETE", "/billings/{billing_id}", "delete-billings-id"},
		{"invoice-items", "GET", "/items", "get-items"},
		{"invoice-items", "POST", "/items", "post-items"},
		{"invoice-items", "GET", "/items/{item_id}", "get-items-id"},
		{"invoice-items", "PUT", "/items/{item_id}", "put-items-id"},
		{"invoice-items", "DELETE", "/items/{item_id}", "delete-items-id"},
		{"invoice-partners", "GET", "/partners", "get-partners"},
		{"invoice-partners", "POST", "/partners", "post-partners"},
		{"invoice-partners", "GET", "/partners/{partner_id}", "get-partners-id"},
		{"invoice-partners", "PUT", "/partners/{partner_id}", "put-partners-id"},
		{"invoice-partners", "DELETE", "/partners/{partner_id}", "delete-partners-id"},
		{"invoice-departments", "GET", "/partners/{partner_id}/departments", "get-partners-id-partner-departments"},
		{"invoice-departments", "POST", "/partners/{partner_id}/departments", "post-partners-id-departments"},
		{"invoice-departments", "GET", "/partners/{partner_id}/departments/{department_id}", "get-partners-partner_id-departments-id"},
		{"invoice-departments", "PUT", "/partners/{partner_id}/departments/{department_id}", "put-partners-partner_id-departments-id"},
		{"invoice-departments", "DELETE", "/partners/{partner_id}/departments/{department_id}", "delete-partners-partner_id-departments-id"},
		{"invoice-quotes", "GET", "/quotes", "getQuotes"},
	} {
		info, err := s.Describe(tc.resource)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		for _, op := range info.Operations {
			if op.Method == tc.method && op.Path == tc.path {
				got = op.Name
			}
		}
		if got != tc.name {
			t.Errorf("%s %s: name = %q, want %q", tc.method, tc.path, got, tc.name)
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
