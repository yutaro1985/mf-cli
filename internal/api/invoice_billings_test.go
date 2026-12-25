package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	invoicemodel "github.com/beatinaniwa/mf-cli/internal/model/invoice"
)

// invoiceTestClient builds a *Client that talks to the test server as
// if it were the production invoice host. It saves a token with both
// invoice scopes so Do()'s auth handshake succeeds.
func invoiceTestClient(t *testing.T, srvURL string) *Client {
	t.Helper()
	cfg := saveTestToken(t, "valid-token")
	cfg.InvoiceBaseURL = srvURL
	c, err := NewInvoiceClient(cfg, false)
	if err != nil {
		t.Fatalf("NewInvoiceClient: %v", err)
	}
	return c
}

func TestGetBillings_Defaults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/billings" {
			t.Errorf("path = %q, want /api/v3/billings", r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("RawQuery = %q, want empty", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[],"pagination":{"total_count":0,"total_pages":0,"per_page":100,"current_page":1}}`)
	}))
	defer srv.Close()

	c := invoiceTestClient(t, srv.URL)
	if _, err := c.GetBillings(context.Background(), BillingListParams{}); err != nil {
		t.Fatalf("GetBillings error: %v", err)
	}
}

func TestGetBillings_AllParams(t *testing.T) {
	page := 2
	per := 50
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[],"pagination":{"total_count":0,"total_pages":0,"per_page":50,"current_page":2}}`)
	}))
	defer srv.Close()

	c := invoiceTestClient(t, srv.URL)
	_, err := c.GetBillings(context.Background(), BillingListParams{
		Page: &page, PerPage: &per,
		RangeKey: "billing_date", From: "2024-01-01", To: "2024-12-31",
		Q: "search", PartnerID: "p1", DocumentNumber: "INV-1",
		Status: "下書き,ロック中", PartnerName: "Acme", Tags: "a,b",
	})
	if err != nil {
		t.Fatalf("GetBillings error: %v", err)
	}
	for _, want := range []string{
		"page=2", "per_page=50",
		"range_key=billing_date", "from=2024-01-01", "to=2024-12-31",
		"q=search", "partner_id=p1", "document_number=INV-1",
		"status=", "partner_name=Acme", "tags=a%2Cb",
	} {
		if !strings.Contains(seen, want) {
			t.Errorf("RawQuery missing %q: %s", want, seen)
		}
	}
}

func TestGetBilling_PathContainsEscapedID(t *testing.T) {
	var seenURI string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenURI = r.RequestURI
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"x/y","use_invoice_template":true}`)
	}))
	defer srv.Close()

	c := invoiceTestClient(t, srv.URL)
	if _, err := c.GetBilling(context.Background(), "x/y?z#a"); err != nil {
		t.Fatalf("GetBilling error: %v", err)
	}
	// `/`, `?`, `#` must be percent-escaped in the path segment.
	if !strings.HasPrefix(seenURI, "/api/v3/billings/x%2Fy%3Fz%23a") {
		t.Errorf("path not escaped: %s", seenURI)
	}
}

func TestGetBilling_BlankIDRejected(t *testing.T) {
	c := invoiceTestClient(t, "https://placeholder.test")
	for _, id := range []string{"", "  ", "\t", "\n"} {
		_, err := c.GetBilling(context.Background(), id)
		if err == nil {
			t.Errorf("GetBilling(%q) expected error", id)
		}
	}
}

func TestCreateBilling_PathAndBody(t *testing.T) {
	var seenPath string
	var seenBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		seenBody = body
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"id":"new"}`)
	}))
	defer srv.Close()

	c := invoiceTestClient(t, srv.URL)
	str := func(s string) *string { return &s }
	dec := func(s string) *json.Number { n := json.Number(s); return &n }
	req := &invoicemodel.CreateBillingRequest{
		DepartmentID: "dept-1",
		BillingDate:  "2024-04-01",
		Title:        str("April"),
		Items: []invoicemodel.CreateBillingItem{
			{Name: str("Consult"), Price: dec("10000.25"), Quantity: dec("1"), Excise: str("ten_percent")},
		},
	}
	if _, err := c.CreateBilling(context.Background(), req); err != nil {
		t.Fatalf("CreateBilling: %v", err)
	}
	if seenPath != "/api/v3/invoice_template_billings" {
		t.Errorf("path = %q", seenPath)
	}
	s := string(seenBody)
	for _, want := range []string{
		`"department_id":"dept-1"`,
		`"billing_date":"2024-04-01"`,
		`"title":"April"`,
		`"price":10000.25`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("body missing %q: %s", want, s)
		}
	}
}

func TestUpdateBilling_PathContainsID(t *testing.T) {
	var seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("Method = %s, want PUT", r.Method)
		}
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"abc"}`)
	}))
	defer srv.Close()

	c := invoiceTestClient(t, srv.URL)
	if _, err := c.UpdateBilling(context.Background(), "abc", &invoicemodel.UpdateBillingRequest{}); err != nil {
		t.Fatalf("UpdateBilling: %v", err)
	}
	if seenPath != "/api/v3/billings/abc" {
		t.Errorf("path = %q", seenPath)
	}
}

func TestDeleteBilling_NoContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("Method = %s, want DELETE", r.Method)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := invoiceTestClient(t, srv.URL)
	if err := c.DeleteBilling(context.Background(), "abc"); err != nil {
		t.Fatalf("DeleteBilling: %v", err)
	}
}

func TestCreateBilling_429NotRetried(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"errors":[{"code":"rate_limit","message":"slow down"}]}`)
	}))
	defer srv.Close()

	c := invoiceTestClient(t, srv.URL)
	_, err := c.CreateBilling(context.Background(), &invoicemodel.CreateBillingRequest{
		DepartmentID: "dept-1",
		BillingDate:  "2024-04-01",
	})
	if err == nil {
		t.Fatal("expected error on 429")
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Errorf("server hit %d times, want 1 (no retry on POST)", calls)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T (%v)", err, err)
	}
	if apiErr.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d", apiErr.StatusCode)
	}
}

func TestBuildCreateBillingRequest_DryRun(t *testing.T) {
	c := invoiceTestClient(t, "https://invoice.test")
	out, err := c.BuildCreateBillingRequest(&invoicemodel.CreateBillingRequest{
		DepartmentID: "dept-1",
		BillingDate:  "2024-04-01",
	})
	if err != nil {
		t.Fatalf("BuildCreateBillingRequest: %v", err)
	}
	if out.Method != "POST" {
		t.Errorf("Method = %s", out.Method)
	}
	if !strings.HasSuffix(out.URL, "/api/v3/invoice_template_billings") {
		t.Errorf("URL = %s", out.URL)
	}
}

func TestBuildDeleteBillingRequest_EscapesID(t *testing.T) {
	c := invoiceTestClient(t, "https://invoice.test")
	out, err := c.BuildDeleteBillingRequest("a/b%c")
	if err != nil {
		t.Fatalf("BuildDeleteBillingRequest: %v", err)
	}
	if !strings.Contains(out.URL, "a%2Fb%25c") {
		t.Errorf("URL did not escape ID: %s", out.URL)
	}
}

func TestDownloadBillingPDF_BearerBoundary(t *testing.T) {
	for _, route := range []string{"direct", "redirect", "metadata redirect"} {
		t.Run(route, func(t *testing.T) {
			var received atomic.Int32
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received.Add(1)
				if r.Header.Get("Authorization") != "" || r.Referer() != "" {
					t.Error("credentials or source URL reached another origin")
				}
				w.Write([]byte("%PDF-1.7\n%%EOF"))
			}))
			defer other.Close()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v3/billings/example" {
					if r.Header.Get("Authorization") != "Bearer valid-token" {
						t.Error("missing API authorization")
					}
					switch route {
					case "metadata redirect":
						http.Redirect(w, r, other.URL+"/?signature=private", http.StatusFound)
					case "direct":
						fmt.Fprintf(w, `{"pdf_url":"%s"}`, other.URL)
					case "redirect":
						fmt.Fprintf(w, `{"pdf_url":"http://%s/file?signature=private"}`, r.Host)
					}
					return
				}
				if r.URL.Path == "/file" {
					if r.Header.Get("Authorization") != "Bearer valid-token" {
						t.Error("missing same-origin authorization")
					}
					http.Redirect(w, r, "/hop", http.StatusFound)
					return
				}
				if r.Header.Get("Authorization") != "" || r.Referer() != "" {
					t.Error("credentials reached same-origin redirect")
				}
				http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
			}))
			defer srv.Close()
			var dst strings.Builder
			err := invoiceTestClient(t, srv.URL).DownloadBillingPDF(t.Context(), "example", &dst)
			if route == "metadata redirect" {
				if err != nil && strings.Contains(err.Error(), "private") {
					t.Error("metadata redirect exposed the signed URL")
				}
				if err == nil || received.Load() != 0 {
					t.Errorf("followed metadata redirect: %v", err)
				}
			} else if err != nil || received.Load() != 1 || dst.String() != "%PDF-1.7\n%%EOF" {
				t.Errorf("download = %q, err=%v", dst.String(), err)
			}
		})
	}
}
