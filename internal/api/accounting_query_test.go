package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestClient_AccountingQuery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.RequestURI)
	}))
	defer srv.Close()
	cfg := saveTestToken(t, "test-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)
	const id = "A%2B%2F%3D"

	got, err := c.GetJournals(t.Context(), JournalListParams{AccountID: id, StartDate: "2026-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "/api/v3/journals?account_id=" + id + "&start_date=2026-01-01"; string(got) != want {
		t.Errorf("journals list sent %q, want %q", got, want)
	}

	got, err = c.GetSubAccounts(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if want := "/api/v3/sub_accounts?account_id=" + id; string(got) != want {
		t.Errorf("sub-accounts sent %q, want %q", got, want)
	}

	const path = "/api/v3/journals"
	q := url.Values{
		"account_id":      {id},
		"transaction_ids": {id, "B+%26%3D"},
		"content":         {"50%OFF + 日本語 %2B"},
	}
	got, err = c.Get(t.Context(), path, q)
	if err != nil {
		t.Fatal(err)
	}
	want := path + "?account_id=" + id + "&content=50%25OFF+%2B+%E6%97%A5%E6%9C%AC%E8%AA%9E+%252B&transaction_ids=" + id + "&transaction_ids=B%2B%26%3D"
	if string(got) != want {
		t.Errorf("sent %q, want %q", got, want)
	}
	dry, err := c.BuildRequest(http.MethodGet, path, q, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dry.URL != srv.URL+string(got) {
		t.Errorf("dry-run URL %q differs from request %q", dry.URL, got)
	}

	q.Add("transaction_ids", "bad%ZZ")
	if _, err := c.Get(t.Context(), path, q); err == nil {
		t.Error("GET accepted malformed ID")
	}
	if _, err := c.BuildRequest(http.MethodGet, path, q, nil); err == nil {
		t.Error("dry-run accepted malformed ID")
	}
}
