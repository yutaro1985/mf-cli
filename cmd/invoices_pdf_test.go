package cmd

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beatinaniwa/mf-cli/internal/auth"
	"github.com/beatinaniwa/mf-cli/internal/config"
)

func TestInvoicesPDF_LatestURL(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Errorf("missing authenticated GET on %s", r.URL.Path)
		}
		if r.URL.Path == "/api/v3/billings/example" {
			fmt.Fprintf(w, `{"pdf_url":"http://%s/file/%d"}`, r.Host, calls.Add(1))
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		fmt.Fprintf(w, "%%PDF-1.7\n%s\n%%%%EOF\n", r.URL.Path)
	}))
	defer server.Close()
	cfg := &config.Config{ConfigDir: t.TempDir(), InvoiceBaseURL: server.URL}
	if err := auth.SaveToken(cfg, &auth.Token{AccessToken: "synthetic", Expiry: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	deps := productionDeps()
	deps.loadConfig = func() (*config.Config, error) { return cfg, nil }
	var stdout, stderr bytes.Buffer
	deps.stdout, deps.stderr = &stdout, &stderr
	dir := t.TempDir()
	for i := 1; i <= 2; i++ {
		path := filepath.Join(dir, fmt.Sprintf("%d.pdf", i))
		root := newInvoicesCmd(deps)
		root.SetArgs([]string{"pdf", "example", "--output", path})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != fmt.Sprintf("%%PDF-1.7\n/file/%d\n%%%%EOF\n", i) || !bytes.Contains(stdout.Bytes(), []byte(path)) || stderr.Len() != 0 {
			t.Fatalf("file=%q err=%v stdout=%q stderr=%q", data, err, &stdout, &stderr)
		}
	}
}

func TestInvoicesPDF_InvalidArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"", "--output", "unused"}, {"  ", "--output", "unused"}, {"example"}, {"example", "--output", "  "}} {
		deps, out, errOut := invoiceTestDeps(nil, nil, readScopes(), "")
		deps.loadConfig = func() (*config.Config, error) { t.Fatal("configuration accessed before validation"); return nil, nil }
		root := newInvoicesCmd(deps)
		root.SetArgs(append([]string{"pdf"}, args...))
		if execute(root) != 1 || out.Len() != 0 || errOut.Len() == 0 {
			t.Errorf("args=%q stdout=%q stderr=%q", args, out, errOut)
		}
	}
}

func TestInvoicesPDF_DownloadFailure(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body, reason string
	}{
		{"missing URL", 0, "", "pdf_url"},
		{"HTTP error", 500, "%PDF-1.7\n%%EOF", "500"},
		{"partial response", 206, "%PDF-1.7\n%%EOF", "206"},
		{"fake PDF", 200, "<html>login</html>", "PDF"},
		{"truncated", 200, "%PDF-1.7\npartial", "PDF"},
		{"interrupted", 200, "%PDF-1.7\n%%EOF", "PDF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v3/billings/example" {
					if tc.status == 0 {
						fmt.Fprint(w, "{}")
						return
					}
					fmt.Fprintf(w, `{"pdf_url":"http://%s/download?signature=private"}`, r.Host)
					return
				}
				w.Header().Set("Content-Type", "application/pdf")
				if tc.name == "interrupted" {
					w.Header().Set("Content-Length", "500")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			cfg := &config.Config{ConfigDir: t.TempDir(), InvoiceBaseURL: server.URL}
			if err := auth.SaveToken(cfg, &auth.Token{AccessToken: "synthetic", Expiry: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			deps := productionDeps()
			deps.loadConfig = func() (*config.Config, error) { return cfg, nil }
			for _, existing := range []bool{false, true} {
				var stdout, stderr bytes.Buffer
				deps.stdout, deps.stderr = &stdout, &stderr
				dir := t.TempDir()
				path := filepath.Join(dir, "out.pdf")
				args := []string{"pdf", "example", "--output", path}
				want := 0
				if existing {
					if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
						t.Fatal(err)
					}
					want = 1
					args = append(args, "--overwrite")
				}
				root := newInvoicesCmd(deps)
				root.SetArgs(args)
				if code := execute(root); code != 1 || stdout.Len() != 0 || !bytes.Contains(stderr.Bytes(), []byte(tc.reason)) || bytes.Contains(stderr.Bytes(), []byte("private")) {
					t.Errorf("exit=%d stdout=%q stderr=%q", code, &stdout, &stderr)
				}
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != want {
					t.Errorf("files=%v err=%v", entries, err)
				}
				if existing {
					if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
						t.Errorf("original changed: %q %v", data, err)
					}
				}
			}
		})
	}
}

func TestInvoicesPDF_Overwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	pdf := "%PDF-1.7\n%%EOF"
	client := &fakeInvoiceClient{getResp: []byte(pdf)}
	deps, out, errOut := invoiceTestDeps(client, nil, readScopes(), "")
	for _, overwrite := range []bool{false, true} {
		root := newInvoicesCmd(deps)
		args := []string{"pdf", "example", "--output", path}
		want, code := "original", 1
		if overwrite {
			args = append(args, "--overwrite")
			want, code = pdf, 0
		}
		root.SetArgs(args)
		if got := execute(root); got != code {
			t.Fatalf("exit=%d stderr=%q", got, errOut)
		}
		if !overwrite && (client.gotID != "" || errOut.Len() == 0 || out.Len() != 0) {
			t.Error("expected existing destination rejection before download")
		}
		if overwrite && (errOut.Len() != 0 || !bytes.Contains(out.Bytes(), []byte(path))) {
			t.Errorf("stdout=%q stderr=%q", out, errOut)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Errorf("file=%q err=%v", data, err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Errorf("files=%v err=%v", entries, err)
		}
		errOut.Reset()
	}
}
