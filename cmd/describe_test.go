package cmd

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

const minimalAccountingSpec = `
openapi: "3.0.0"
info:
  title: Accounting
  version: "1.0"
paths:
  /api/v3/journals:
    get:
      operationId: list-journals
      summary: List journals
      security:
        - OAuth2:
            - mfc/accounting/journal.read
`

const minimalInvoiceSpec = `
openapi: 3.1.0
info:
  title: Invoice
  version: "1.0"
servers:
  - url: /api/v3
paths:
  /billings:
    get:
      operationId: get-billings
      summary: Get billings
      security:
        - AccessToken:
            - mfc/invoice/data.read
  /invoice_template_billings:
    post:
      operationId: post-invoice-template-billings
      summary: Create invoice
      requestBody:
        $ref: '#/components/requestBodies/BillingNewTemplateCreateRequest'
      security:
        - AccessToken:
            - mfc/invoice/data.write
components:
  requestBodies:
    BillingNewTemplateCreateRequest:
      content:
        application/json:
          schema:
            $ref: '#/components/schemas/BillingNewTemplate'
  schemas:
    BillingNewTemplate:
      type: object
`

func testSpecs() map[string][]byte {
	return map[string][]byte{
		apiAccounting: []byte(minimalAccountingSpec),
		apiInvoice:    []byte(minimalInvoiceSpec),
	}
}

func TestRunDescribe_InvoiceList(t *testing.T) {
	var buf bytes.Buffer
	if err := runDescribe(testSpecs(), apiInvoice, "json", true, "", &buf); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := buf.String()
	for _, name := range []string{"invoices", "invoice-partners", "invoice-departments", "invoice-items"} {
		if !strings.Contains(got, name) {
			t.Errorf("output missing invoice resource %q: %s", name, got)
		}
	}
}

func TestRunDescribe_InvoiceShowsRequestBodyRef(t *testing.T) {
	var buf bytes.Buffer
	if err := runDescribe(testSpecs(), apiInvoice, "json", false, "invoices", &buf); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(buf.String(), "BillingNewTemplate") {
		t.Errorf("expected BillingNewTemplate in describe output, got: %s", buf.String())
	}
}

func TestRunDescribe_TableRequestBodies(t *testing.T) {
	specs := make(map[string][]byte)
	for api, file := range map[string]string{apiAccounting: "../mf_openapi.yaml", apiInvoice: "../iv_openapi.yaml"} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		specs[api] = data
	}
	for _, tc := range []struct{ api, resource, operation, want string }{
		{apiInvoice, "invoices", "POST /billings/{billing_id}/posting", "optional"},
		{apiInvoice, "invoice-quotes", "POST /quotes/{quote_id}/posting", "optional"},
		{apiInvoice, "invoices", "DELETE /billings/{billing_id}/posting", ""},
		{apiInvoice, "invoices", "POST /invoice_template_billings", "optional"},
		{apiAccounting, "journals", "POST /api/v3/journals", "required"},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			var out bytes.Buffer
			if err := runDescribe(specs, tc.api, "table", false, tc.resource, &out); err != nil {
				t.Fatal(err)
			}
			_, rest, ok := strings.Cut(out.String(), "  "+tc.operation+"\n")
			if !ok {
				t.Fatalf("missing operation %s", tc.operation)
			}
			block, _, _ := strings.Cut(rest, "\n\n")
			_, body, present := strings.Cut(block, "  Body:")
			line, _, _ := strings.Cut(body, "\n")
			if present != (tc.want != "") || strings.TrimSpace(line) != tc.want {
				t.Errorf("Body = %q, want %q", strings.TrimSpace(line), tc.want)
			}
		})
	}
}

func TestRunDescribe_AccountingDefault(t *testing.T) {
	var buf bytes.Buffer
	// Empty apiName should default to accounting.
	if err := runDescribe(testSpecs(), "", "json", true, "", &buf); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buf.String()
	// invoice-prefixed names must NOT appear in accounting list.
	if strings.Contains(out, "invoice-") {
		t.Errorf("accounting list unexpectedly includes invoice resources: %s", out)
	}
}

func TestRunDescribe_InvalidAPI(t *testing.T) {
	var buf bytes.Buffer
	err := runDescribe(testSpecs(), "foo", "json", true, "", &buf)
	if err == nil {
		t.Fatal("expected error for unknown --api value")
	}
	if !strings.Contains(err.Error(), "invalid --api") {
		t.Errorf("error should mention invalid --api, got: %v", err)
	}
}

func TestRunDescribe_ResourceRequiredWithoutList(t *testing.T) {
	var buf bytes.Buffer
	err := runDescribe(testSpecs(), apiAccounting, "json", false, "", &buf)
	if err == nil {
		t.Fatal("expected error when no resource and no --list")
	}
}

func TestRunDescribe_MissingSpec(t *testing.T) {
	specs := map[string][]byte{apiAccounting: []byte(minimalAccountingSpec)}
	var buf bytes.Buffer
	err := runDescribe(specs, apiInvoice, "json", true, "", &buf)
	if err == nil {
		t.Fatal("expected error when invoice spec is missing from map")
	}
}
