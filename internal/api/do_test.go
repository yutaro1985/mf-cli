package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beatinaniwa/mf-cli/internal/auth"
	"github.com/beatinaniwa/mf-cli/internal/config"
	"github.com/beatinaniwa/mf-cli/internal/model"
	"github.com/beatinaniwa/mf-cli/internal/output"
)

// saveTestToken persists a non-expired token into a temp dir and returns the config.
func saveTestToken(t *testing.T, accessToken string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		ClientID:  "test-client",
		ConfigDir: dir,
	}
	tok := &auth.Token{
		AccessToken:  accessToken,
		RefreshToken: "test-refresh",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(1 * time.Hour),
		Scopes:       []string{"scope.read"},
	}
	if err := auth.SaveToken(cfg, tok); err != nil {
		t.Fatalf("saveTestToken: %v", err)
	}
	return cfg
}

// ---------------------------------------------------------------------------
// Do() — happy path
// ---------------------------------------------------------------------------

func TestDo_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer valid-token" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer valid-token")
		}
		if r.Method != http.MethodGet {
			t.Errorf("Method = %s, want GET", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(body) != `{"ok":true}` {
		t.Errorf("body = %s, want %s", body, `{"ok":true}`)
	}
}

func TestDo_PostWithBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("Method = %s, want POST", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", ct)
		}
		var reqBody map[string]any
		json.NewDecoder(r.Body).Decode(&reqBody)
		if reqBody["name"] != "test" {
			t.Errorf("body.name = %v, want test", reqBody["name"])
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"123"}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Do(context.Background(), http.MethodPost, "/items", nil, map[string]string{"name": "test"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(body), `"id":"123"`) {
		t.Errorf("body = %s, want to contain id:123", body)
	}
}

// ---------------------------------------------------------------------------
// Do() — 401 → refresh → retry
// ---------------------------------------------------------------------------

func TestDo_401_RefreshSuccess_RetrySucceeds(t *testing.T) {
	var callCount int32

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&callCount, 1)
		authHeader := r.Header.Get("Authorization")

		if n == 1 {
			// First call: return 401
			if authHeader != "Bearer old-token" {
				t.Errorf("first call auth = %q, want Bearer old-token", authHeader)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"errors":[{"code":"unauthorized","message":"token expired"}]}`)
			return
		}
		// Second call after refresh: expect new token
		if authHeader != "Bearer refreshed-token" {
			t.Errorf("retry auth = %q, want Bearer refreshed-token", authHeader)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":"refreshed"}`)
	}))
	defer apiSrv.Close()

	// Mock the token refresh endpoint
	refreshSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "refreshed-token",
			"refresh_token": "new-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer refreshSrv.Close()

	restore := auth.OverrideTokenURL(refreshSrv.URL)
	defer restore()

	cfg := saveTestToken(t, "old-token")
	cfg.BaseURL = apiSrv.URL
	c := NewClient(cfg, false)

	body, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(body) != `{"ok":"refreshed"}` {
		t.Errorf("body = %s, want %s", body, `{"ok":"refreshed"}`)
	}
	if atomic.LoadInt32(&callCount) != 2 {
		t.Errorf("callCount = %d, want 2", atomic.LoadInt32(&callCount))
	}
}

func TestDo_RefreshWithoutExpiry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		wantCalls int32
	}{
		{"expired", 1},
		{"401", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, "old")
			if tc.name == "expired" {
				if err := auth.SaveToken(cfg, &auth.Token{AccessToken: "old", RefreshToken: "test-refresh"}); err != nil {
					t.Fatal(err)
				}
			}
			var calls, refreshes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					if refreshes.Add(1) != 1 || r.PostFormValue("refresh_token") != "test-refresh" {
						t.Error("unexpected refresh")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					fmt.Fprint(w, `{"access_token":"fresh","refresh_token":"rotated","token_type":"Bearer"}`)
					return
				}
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer fresh" {
					w.WriteHeader(http.StatusUnauthorized)
				}
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			start := time.Now()
			_, err := NewClient(cfg, false).Post(t.Context(), "/write", nil)
			if err != nil || calls.Load() != tc.wantCalls || refreshes.Load() != 1 {
				t.Fatalf("POST error = %v, calls = %d, refreshes = %d", err, calls.Load(), refreshes.Load())
			}
			saved, err := auth.LoadToken(cfg)
			if err != nil || saved.AccessToken != "fresh" || saved.RefreshToken != "rotated" ||
				saved.Expiry.Before(start.Add(time.Hour)) || saved.Expiry.After(time.Now().Add(time.Hour)) {
				t.Error("expected both rotated credentials and a one-hour lifetime on disk")
			}
		})
	}
}

func TestDo_401_RefreshFails_ReturnsOriginalError(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"errors":[{"code":"unauthorized","message":"bad token"}]}`)
	}))
	defer apiSrv.Close()

	// Refresh endpoint returns error
	refreshSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer refreshSrv.Close()

	restore := auth.OverrideTokenURL(refreshSrv.URL)
	defer restore()

	cfg := saveTestToken(t, "bad-token")
	cfg.BaseURL = apiSrv.URL
	c := NewClient(cfg, false)

	_, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err == nil {
		t.Fatal("expected error")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T: %v", err, err)
	}
	if apiErr.StatusCode != 401 {
		t.Errorf("StatusCode = %d, want 401", apiErr.StatusCode)
	}
}

func TestDo_401_RefreshSuccess_RetryStillFails(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Always return 401
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"errors":[{"code":"unauthorized","message":"still bad"}]}`)
	}))
	defer apiSrv.Close()

	refreshSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "new-token",
			"refresh_token": "new-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer refreshSrv.Close()

	restore := auth.OverrideTokenURL(refreshSrv.URL)
	defer restore()

	cfg := saveTestToken(t, "old-token")
	cfg.BaseURL = apiSrv.URL
	c := NewClient(cfg, false)

	_, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err == nil {
		t.Fatal("expected error when retry also returns 401")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if apiErr.StatusCode != 401 {
		t.Errorf("StatusCode = %d, want 401", apiErr.StatusCode)
	}
}

// ---------------------------------------------------------------------------
// Do() — GET retry on 429
// ---------------------------------------------------------------------------

func TestDo_GET_429_RetriesAndSucceeds(t *testing.T) {
	var callCount int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&callCount, 1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"errors":[{"code":"rate_limit","message":"slow down"}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(body) != `{"ok":true}` {
		t.Errorf("body = %s, want %s", body, `{"ok":true}`)
	}
	if atomic.LoadInt32(&callCount) != 2 {
		t.Errorf("callCount = %d, want 2", atomic.LoadInt32(&callCount))
	}
}

// ---------------------------------------------------------------------------
// Do() — GET retry on 5xx
// ---------------------------------------------------------------------------

func TestDo_GET_500_RetriesAndSucceeds(t *testing.T) {
	var callCount int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&callCount, 1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"errors":[{"code":"server_error","message":"internal"}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(body) != `{"ok":true}` {
		t.Errorf("body = %s, want %s", body, `{"ok":true}`)
	}
}

func TestDo_GET_500_AllRetriesFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"errors":[{"code":"server_error","message":"down"}]}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	// Cancel quickly to avoid waiting for full backoff (1s+2s+4s=7s).
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	_, err := c.Do(ctx, http.MethodGet, "/test", nil, nil)
	if err == nil {
		t.Fatal("expected error after retries exhausted or context cancelled")
	}
}

// ---------------------------------------------------------------------------
// Do() — non-GET 429
// ---------------------------------------------------------------------------

func TestDo_POST_429_ReturnsErrorWithRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"errors":[{"code":"rate_limit","message":"too many"}]}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	_, err := c.Do(context.Background(), http.MethodPost, "/test", nil, map[string]string{"k": "v"})
	if err == nil {
		t.Fatal("expected error for POST 429")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if apiErr.StatusCode != 429 {
		t.Errorf("StatusCode = %d, want 429", apiErr.StatusCode)
	}
	if !strings.Contains(apiErr.Operation, "retry after 30 seconds") {
		t.Errorf("Operation = %q, want to contain retry info", apiErr.Operation)
	}
}

func TestDo_POST_429_RetryAfterDate(t *testing.T) {
	const date = "Sun, 06 Nov 1994 08:49:37 GMT"
	const legacy = "Sunday, 06-Nov-94 08:49:37 GMT"
	const limited = "rate limited (429)"
	for _, tc := range []struct{ name, retry, token, want string }{
		{"date", date, "valid-token", limited + ", retry after " + date},
		{"legacy", legacy, "valid-token", limited + ", retry after " + date},
		{"secret in original", legacy, "Sunday", limited},
		{"secret in normalized", legacy, "1994", limited},
		{"trailing text", date + " private-data", "valid-token", limited},
		{"arbitrary", "private-data", "valid-token", limited},
		{"negative", "-1", "valid-token", limited},
		{"signed", "+1", "valid-token", limited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", tc.retry)
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer srv.Close()
			cfg := saveTestToken(t, tc.token)
			cfg.BaseURL = srv.URL
			_, err := NewClient(cfg, false).Post(t.Context(), "/", nil)
			var e *APIError
			if !errors.As(err, &e) || e.StatusCode != 429 || calls.Load() != 1 {
				t.Fatal("expected one request returning 429")
			}
			if e.Operation != tc.want {
				t.Errorf("Operation = %q, want %q", e.Operation, tc.want)
			}
		})
	}
}

func TestDo_POST_429_Markup(t *testing.T) {
	for _, tc := range []struct{ media, retry, want string }{
		{"text/html", "30", "rate limited (429), retry after 30 seconds"},
		{"application/xml", "987654", "rate limited (429)"},
	} {
		t.Run(tc.media, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.media)
				w.Header().Set("Retry-After", tc.retry)
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, "<p>private 987654</p>")
			}))
			defer srv.Close()
			cfg := saveTestToken(t, "987654")
			cfg.BaseURL = srv.URL
			err := checkPrivateError(t, func() error {
				_, err := NewClient(cfg, true).Post(t.Context(), "/", nil)
				return err
			}, "private", "987654")
			var e *APIError
			if !errors.As(err, &e) || e.StatusCode != 429 || e.RawResponse != "" || len(e.Errors) != 0 || e.Operation != tc.want {
				t.Errorf("expected status only with operation %q", tc.want)
			}
		})
	}
}

func TestDo_POST_429_NoRetryAfterHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"errors":[{"code":"rate_limit","message":"too many"}]}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	_, err := c.Do(context.Background(), http.MethodPost, "/test", nil, nil)
	if err == nil {
		t.Fatal("expected error for POST 429")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if apiErr.Operation != "rate limited (429)" {
		t.Errorf("Operation = %q, want %q", apiErr.Operation, "rate limited (429)")
	}
}

// ---------------------------------------------------------------------------
// Do() — 4xx error
// ---------------------------------------------------------------------------

func TestDo_400_ReturnsAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"errors":[{"code":"invalid","message":"bad request"}]}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	_, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err == nil {
		t.Fatal("expected error for 400")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if apiErr.StatusCode != 400 {
		t.Errorf("StatusCode = %d, want 400", apiErr.StatusCode)
	}
	if len(apiErr.Errors) != 1 || apiErr.Errors[0].Code != "invalid" {
		t.Errorf("Errors = %+v, want code=invalid", apiErr.Errors)
	}
}

func TestDo_404_ReturnsAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `not found`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	_, err := c.Do(context.Background(), http.MethodGet, "/missing", nil, nil)
	if err == nil {
		t.Fatal("expected error for 404")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if apiErr.StatusCode != 404 {
		t.Errorf("StatusCode = %d, want 404", apiErr.StatusCode)
	}
	if apiErr.RawResponse != "not found" {
		t.Errorf("RawResponse = %q, want %q", apiErr.RawResponse, "not found")
	}
}

// ---------------------------------------------------------------------------
// Do() — no token file
// ---------------------------------------------------------------------------

func TestDo_NoTokenFile_ReturnsError(t *testing.T) {
	cfg := &config.Config{
		ClientID:  "test",
		ConfigDir: t.TempDir(), // empty dir, no token file
		BaseURL:   "http://localhost",
	}
	c := NewClient(cfg, false)

	_, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err == nil {
		t.Fatal("expected error when no token file exists")
	}
	if !strings.Contains(err.Error(), "getting valid token") {
		t.Errorf("error = %q, want to contain 'getting valid token'", err.Error())
	}
}

// ---------------------------------------------------------------------------
// Do() — debug mode
// ---------------------------------------------------------------------------

func TestDo_DebugMode_DoesNotBreak(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "valid-token")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, true) // debug enabled

	body, err := c.Do(context.Background(), http.MethodGet, "/test", nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(body) != `{"ok":true}` {
		t.Errorf("body = %s, want %s", body, `{"ok":true}`)
	}
}

// ---------------------------------------------------------------------------
// Convenience methods
// ---------------------------------------------------------------------------

func TestGet_CallsDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("Method = %s, want GET", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"method":"get"}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "tok")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Get(context.Background(), "/test", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(body), "get") {
		t.Errorf("body = %s", body)
	}
}

func TestPost_CallsDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("Method = %s, want POST", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"method":"post"}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "tok")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Post(context.Background(), "/test", map[string]string{"k": "v"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(body), "post") {
		t.Errorf("body = %s", body)
	}
}

func TestPut_CallsDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("Method = %s, want PUT", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"method":"put"}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "tok")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Put(context.Background(), "/test", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(body), "put") {
		t.Errorf("body = %s", body)
	}
}

func TestDelete_CallsDo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("Method = %s, want DELETE", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"method":"delete"}`)
	}))
	defer srv.Close()

	cfg := saveTestToken(t, "tok")
	cfg.BaseURL = srv.URL
	c := NewClient(cfg, false)

	body, err := c.Delete(context.Background(), "/test", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(body), "delete") {
		t.Errorf("body = %s", body)
	}
}

func TestDo_Concurrent401AndExpiry(t *testing.T) {
	const childMode = "mf-test-refresh"
	if flag.Arg(0) == childMode {
		addr, err := netip.ParseAddrPort(flag.Arg(1))
		if err != nil || !addr.Addr().IsLoopback() {
			t.Fatal("expected loopback test server")
		}
		server := "http://" + addr.String()
		defer auth.OverrideTokenURL(server + "/token")()
		cfg := &config.Config{ConfigDir: ".", ClientID: "test-client", BaseURL: server}
		if tok, err := auth.LoadToken(cfg); err != nil || tok.AccessToken != "expired" || tok.RefreshToken != "latest" {
			t.Fatal("missing expired test token")
		}
		client := NewClient(cfg, false)
		client.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		body, err := client.Get(t.Context(), "/resource", nil)
		if err != nil || string(body) != "ok" {
			t.Fatalf("child request failed: %v", err)
		}
		return
	}
	for _, tc := range []struct {
		name              string
		rejected, expired int
		refresh           string
	}{
		{"mixed", 2, 2, "latest"},
		{"process", 1, 1, "latest"},
		{"401", 2, 0, "test-refresh"},
		{"expiry", 0, 2, "latest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, "old")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			arrived := make(chan struct{}, 2)
			release := make(chan struct{})
			var refreshes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					if refreshes.Add(1) == 1 && tc.name == "process" {
						// Return 401 while the child is refreshing the expired token.
						close(release)
					}
					if r.FormValue("refresh_token") != tc.refresh {
						t.Error("used stale refresh token")
					}
					fmt.Fprint(w, `{"access_token":"fresh","refresh_token":"rotated","expires_in":3600}`)
					return
				}
				switch r.Header.Get("Authorization") {
				case "Bearer old":
					arrived <- struct{}{}
					select {
					case <-release:
					case <-ctx.Done():
					}
					w.WriteHeader(http.StatusUnauthorized)
				case "Bearer fresh":
					fmt.Fprint(w, "ok")
				default:
					t.Error("unexpected authorization")
				}
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			c := NewClient(cfg, false)
			results := make(chan error, 4)
			get := func() {
				body, err := c.Get(ctx, "/resource", nil)
				if err == nil && string(body) != "ok" {
					err = errors.New("missing replay")
				}
				results <- err
			}
			for range tc.rejected {
				go get()
			}
			for range tc.rejected {
				select {
				case <-arrived:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if tc.expired > 0 {
				current, err := auth.LoadToken(cfg)
				if err != nil {
					t.Fatal(err)
				}
				current.AccessToken, current.RefreshToken, current.Expiry = "expired", "latest", time.Time{}
				data, err := json.Marshal(current)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(auth.TokenPath(cfg), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "process" {
				child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDo_Concurrent401AndExpiry$", "--", childMode, srv.Listener.Addr().String())
				child.Dir = cfg.ConfigDir
				child.Env = []string{"GORACE=atexit_sleep_ms=0"}
				go func() { results <- child.Run() }()
			} else {
				for range tc.expired {
					go get()
				}
				close(release)
			}
			for range tc.rejected + tc.expired {
				if err := <-results; err != nil {
					t.Error(err)
				}
			}
			if n := refreshes.Load(); n != 1 {
				t.Errorf("refresh calls = %d, want 1", n)
			}
			saved, err := auth.LoadToken(cfg)
			if err != nil || saved.AccessToken != "fresh" || saved.RefreshToken != "rotated" {
				t.Error("rotation not persisted")
			}
			get()
			if err := <-results; err != nil {
				t.Error(err)
			}
		})
	}
}

func TestDo_IgnoresInheritedRefreshURL(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	cfg := saveTestToken(t, "unrelated")
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDo_Concurrent401AndExpiry$/^process$")
	child.Dir = cfg.ConfigDir
	child.Env = []string{"MF_TEST_REFRESH_URL=" + srv.URL, "GORACE=atexit_sleep_ms=0"}
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("refresh test failed: %v: %s", err, out)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("inherited MF_TEST_REFRESH_URL received %d requests, want 0", n)
	}
}

func TestDo_RefreshSaveFailure(t *testing.T) {
	for _, tc := range []struct {
		name     string
		requests int32
	}{
		{"401", 1},
		{"expiry", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
			token := &auth.Token{AccessToken: "old", RefreshToken: "original"}
			if tc.name == "401" {
				token.Expiry = time.Now().Add(time.Hour)
			}
			if err := auth.SaveToken(cfg, token); err != nil {
				t.Fatal(err)
			}
			path := auth.TokenPath(cfg)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var refreshes, requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/token" {
					requests.Add(1)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				refreshes.Add(1)
				// Unlink the reserved file so the final rename fails after a successful refresh.
				tmp, err := filepath.Glob(path + ".tmp-*")
				if err != nil || len(tmp) != 1 {
					t.Error("expected one reserved token file")
				} else if err := os.Remove(tmp[0]); err != nil {
					t.Error(err)
				}
				fmt.Fprint(w, `{"access_token":"fresh","refresh_token":"rotated","expires_in":3600}`)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			_, err = NewClient(cfg, false).Post(t.Context(), "/resource", nil)
			if tc.name == "401" {
				var e *APIError
				if !errors.As(err, &e) || e.StatusCode != 401 {
					t.Error("expected original 401 after save failure")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected save failure, got %v", err)
			}
			if refreshes.Load() != 1 || requests.Load() != tc.requests {
				t.Errorf("refreshes = %d, requests = %d, want 1 and %d", refreshes.Load(), requests.Load(), tc.requests)
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
				t.Error("save failure changed the previous token")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := auth.RemoveToken(ctx, cfg); err != nil {
				t.Errorf("logout could not acquire the lock: %v", err)
			}
		})
	}
}

func TestDo_401LockAndCancellation(t *testing.T) {
	first := saveTestToken(t, "first")
	other := saveTestToken(t, "other")
	other.ClientID = "other-client"
	entered := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if r.FormValue("client_id") == first.ClientID {
				entered <- struct{}{}
				<-r.Context().Done()
				return
			}
			fmt.Fprint(w, `{"access_token":"updated","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") == "Bearer updated" {
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, "private-error")
	}))
	defer srv.Close()
	defer auth.OverrideTokenURL(srv.URL + "/token")()
	first.BaseURL = srv.URL
	other.BaseURL = srv.URL
	c := NewClient(first, false)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := c.Get(ctx, "/", nil); result <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if _, err := c.Get(wait, "/", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("lock deadline not returned")
	}
	if len(entered) != 0 {
		t.Error("second refresh started while locked")
	}
	if _, err := NewClient(other, false).Get(ctx, "/", nil); err != nil {
		t.Errorf("independent refresh failed: %v", err)
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Error("HTTP cancellation not returned")
	}
	saved, err := auth.LoadToken(first)
	if err != nil || saved.AccessToken != "first" {
		t.Fatal("canceled refresh changed disk")
	}
	check, done := context.WithTimeout(t.Context(), time.Second)
	defer done()
	saved.AccessToken = "different"
	if _, _, err := auth.RefreshIfNeeded(check, first, saved); err != nil {
		t.Errorf("lock not released: %v", err)
	}
}

func TestDo_401AfterRetryRedactsCredentials(t *testing.T) {
	for _, status := range []int{200, 400} {
		var refreshes, requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				refreshes.Add(1)
				w.WriteHeader(status)
				fmt.Fprint(w, `{"access_token":"private-new","refresh_token":"private-next","expires_in":3600}`)
				return
			}
			if requests.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, r.Header.Get("Authorization"), " private-body")
		}))
		cfg := saveTestToken(t, "private-old")
		cfg.BaseURL = srv.URL
		restore := auth.OverrideTokenURL(srv.URL + "/token")
		_, err := NewClient(cfg, true).Get(t.Context(), "/", nil)
		restore()
		srv.Close()
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 || strings.Contains(err.Error(), "private-") || apiErr.RawResponse != "" {
			t.Error("expected sanitized 401")
		}
		if refreshes.Load() != 1 {
			t.Error("expected one refresh after retry")
		}
	}
}

func TestDo_RedactsReplayError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			fmt.Fprint(w, `{"access_token":"private-new","refresh_token":"private-rotated","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") == "Bearer private-old" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"errors":[{"code":"invalid","message":"Bearer private-new private-rotated private-secret private-old"}]}`)
	}))
	defer srv.Close()
	defer auth.OverrideTokenURL(srv.URL + "/token")()
	cfg := saveTestToken(t, "private-old")
	cfg.BaseURL = srv.URL
	cfg.ClientSecret = "private-secret"
	_, err := NewClient(cfg, false).Get(t.Context(), "/", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 || strings.Contains(fmt.Sprintf("%#v", apiErr), "private-") {
		t.Fatal("expected sanitized replay error")
	}
}

func checkPrivateError(t *testing.T, call func() error, secrets ...string) error {
	t.Helper()
	log, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = log
	defer func() {
		os.Stderr = original
		if closeErr := log.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	err = call()
	if err == nil {
		t.Fatal("expected failure")
	}

	output, readErr := os.ReadFile(log.Name())
	if readErr != nil {
		t.Fatal(readErr)
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && !strings.Contains(string(output), "[DEBUG]") {
		t.Fatal("expected debug output")
	}
	for _, secret := range append(secrets, "private-") {
		for cause := err; cause != nil; cause = errors.Unwrap(cause) {
			if strings.Contains(cause.Error(), secret) || strings.Contains(fmt.Sprintf("%#v", cause), secret) {
				t.Fatal("credential in error chain")
			}
		}
		if strings.Contains(string(output), secret) {
			t.Fatal("credential on stderr")
		}
	}
	return err
}

func TestDo_HTTPDeadline(t *testing.T) {
	for _, phase := range []string{"headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if phase == "body" {
					fmt.Fprint(w, "private-body")
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}))
			defer srv.Close()
			cfg := saveTestToken(t, "private-access")
			cfg.BaseURL = srv.URL
			client := NewClient(cfg, true)
			client.httpClient.Timeout = 150 * time.Millisecond
			err := checkPrivateError(t, func() error {
				_, err := client.Get(t.Context(), "/?secret=private-query", nil)
				return err
			})
			if t.Context().Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("HTTP deadline lost with live parent: %v", err)
			}
		})
	}
}

func TestDo_RedactsRequestFailures(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	for _, tc := range []struct{ name, method, path string }{
		{"parse", http.MethodGet, "/%zz?access_token=private-query"},
		{"build", "bad private-method", "/"},
		{"transport", http.MethodGet, "/?client_secret=private-query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, "private-access")
			cfg.BaseURL = strings.Replace(srv.URL, "://", "://private-user:private-pass@", 1)
			err := checkPrivateError(t, func() error {
				_, err := NewClient(cfg, true).Do(t.Context(), tc.method, tc.path, nil, nil)
				return err
			})
			if errors.Unwrap(err) != nil {
				t.Error("unexpected wrapped request error")
			}
		})
	}
}

func TestDo_401ErrorCodesInCLIJSON(t *testing.T) {
	const missing = "no_authentication_information"
	const invalid = "access_token_is_not_active_or_invalid"
	for _, tc := range []struct{ name, code, old, next, want string }{
		{"missing", missing, "old", "", missing},
		{"invalid", invalid, "old", "", invalid},
		{"replay missing", missing, "old", "fresh", missing},
		{"replay invalid", invalid, "old", "fresh", invalid},
		{"arbitrary", "private-detail", "old", "", ""},
		{"old credential", missing, missing, "fresh", ""},
		{"new credential", invalid, "old", invalid, ""},
		{"scope credential", "invalid_scope", "invalid_scope", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, tc.old)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					if tc.next == "" {
						http.Error(w, "private-refresh", http.StatusBadRequest)
						return
					}
					fmt.Fprintf(w, `{"access_token":%q,"expires_in":3600}`, tc.next)
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				if tc.next != "" && r.Header.Get("Authorization") == "Bearer "+tc.old {
					fmt.Fprint(w, `{"error":"insufficient_scope"}`)
					return
				}
				fmt.Fprintf(w, `{"errors":[{"code":%q,"message":"private-message"}],"extra":"private-body"}`, tc.code)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			_, err := NewClient(cfg, false).Get(t.Context(), "/", nil)
			var e *APIError
			if !errors.As(err, &e) || e.StatusCode != 401 {
				t.Fatalf("expected 401, got %v", err)
			}
			var buf bytes.Buffer
			output.PrintError(&buf, e.Error(), e.StatusCode, e.Operation, e.Errors, e.RawResponse)
			var result model.ErrorResponse
			if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if e.RawResponse != "" || strings.Contains(buf.String(), "private-") {
				t.Fatal("401 exposed server text")
			}
			if tc.want == "" {
				if len(result.Errors) != 0 || strings.Contains(buf.String(), tc.code) {
					t.Error("401 exposed an unknown code or credential")
				}
			} else if len(result.Errors) != 1 || result.Errors[0] != (model.ErrorDetail{Code: tc.want}) {
				t.Errorf("got %d error details, want only %s", len(result.Errors), tc.want)
			}
		})
	}
}

func TestDo_ReplayPreservesScopeCode(t *testing.T) {
	for _, tc := range []struct{ code, body string }{
		{"insufficient_scope", `{"error":"insufficient_scope","error_description":"private-access private-secret","error_uri":"private-uri"}`},
		{"invalid_scope", `{"errors":[{"code":"invalid_scope","message":"private-next"}]}`},
		{"", `{"error":"private-unknown","error_description":"insufficient_scope"}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				fmt.Fprint(w, `{"access_token":"private-next","refresh_token":"private-rotated","expires_in":3600}`)
				return
			}
			if r.Header.Get("Authorization") == "Bearer private-access" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="private-header"`)
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, tc.body)
		}))
		cfg := saveTestToken(t, "private-access")
		cfg.BaseURL = srv.URL
		cfg.ClientSecret = "private-secret"
		restore := auth.OverrideTokenURL(srv.URL + "/token")
		err := checkPrivateError(t, func() error {
			defer srv.Close()
			defer restore()
			_, err := NewClient(cfg, true).Get(t.Context(), "/?access_token=private-query", nil)
			return err
		})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 403 || apiErr.RawResponse != "" {
			t.Fatal("expected sanitized 403")
		}
		if tc.code == "" {
			if len(apiErr.Errors) != 0 {
				t.Error("unexpected scope signal")
			}
		} else if len(apiErr.Errors) != 1 || apiErr.Errors[0].Code != tc.code || apiErr.Errors[0].Message != "" {
			t.Errorf("expected only %s", tc.code)
		}
	}
}

func TestDo_RedactsScopeErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		expired bool
		status  int
		code    string
	}{
		{"initial", false, 403, "insufficient_scope"},
		{"expired", true, 403, "insufficient_scope"},
		{"refresh failure", false, 401, "invalid_scope"},
		{"description only", false, 403, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, "private-old")
			cfg.ClientSecret = "private-secret"
			if tc.expired {
				if err := auth.SaveToken(cfg, &auth.Token{AccessToken: "private-old", RefreshToken: "private-refresh"}); err != nil {
					t.Fatal(err)
				}
			}
			var refreshes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					refreshes.Add(1)
					if tc.status == 401 {
						http.Error(w, "private-failure", 400)
						return
					}
					fmt.Fprint(w, `{"access_token":"private-new","expires_in":3600}`)
					return
				}
				w.Header().Set("WWW-Authenticate", `Bearer realm="private-header"`)
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"error":%q,"error_description":"Bearer token private-secret requires more scopes for access_token insufficient_scope"}`, tc.code)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			err := checkPrivateError(t, func() error {
				_, err := NewClient(cfg, true).Get(t.Context(), "/", nil)
				return err
			})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != tc.status || apiErr.RawResponse != "" {
				t.Fatal("expected sanitized API error")
			}
			if tc.code == "" {
				if len(apiErr.Errors) != 0 {
					t.Fatal("description triggered scope hint")
				}
			} else if len(apiErr.Errors) != 1 || apiErr.Errors[0].Code != tc.code || apiErr.Errors[0].Message != "" {
				t.Errorf("expected only %s", tc.code)
			}
			if (tc.expired || tc.status == 401) != (refreshes.Load() == 1) {
				t.Error("unexpected refresh count")
			}
		})
	}
}

func TestDo_RedactsOnlyResponseFields(t *testing.T) {
	const ordinary = `{"errors":[{"code":"invalid","message":"bad request"}]}`
	for _, tc := range []struct{ name, token, body, code, message string }{
		{"prefix", "A", ordinary, "invalid", "bad request"},
		{"status", "400", ordinary, "invalid", "bad request"},
		{"raw", "private-token", "rejected private-token", "", ""},
		{"code", "private-token", `{"errors":[{"code":"private-token","message":"bad request"}]}`, "", ""},
		{"message", "private-token", `{"errors":[{"code":"invalid","message":"private-secret"}]}`, "", ""},
		{"scope", "private-token", `{"errors":[{"code":"insufficient_scope","message":"private-token"}]}`, "insufficient_scope", ""},
		{"oauth", "private-token", `{"error":"invalid_scope","error_description":"private-secret"}`, "invalid_scope", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			cfg := saveTestToken(t, tc.token)
			cfg.ClientSecret = "private-secret"
			cfg.BaseURL = srv.URL
			err := checkPrivateError(t, func() error {
				_, err := NewClient(cfg, true).Get(t.Context(), "/", nil)
				return err
			})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 || apiErr.RawResponse != "" {
				t.Fatal("expected 400 without raw response")
			}
			if tc.code == "" {
				if len(apiErr.Errors) != 0 {
					t.Error("expected redacted details")
				}
				return
			}
			if len(apiErr.Errors) != 1 || apiErr.Errors[0].Code != tc.code || apiErr.Errors[0].Message != tc.message {
				t.Errorf("expected code %s and message %q", tc.code, tc.message)
			}
			if tc.message != "" && !strings.Contains(err.Error(), "[invalid] bad request") {
				t.Error("missing formatted detail")
			}
		})
	}
}

func TestDo_401StopsAfterSessionChange(t *testing.T) {
	for _, change := range []string{"login", "logout"} {
		t.Run(change, func(t *testing.T) {
			cfg := saveTestToken(t, "old")
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 {
					t.Error("unexpected refresh or replay")
					return
				}
				var err error
				if change == "login" {
					err = auth.SaveToken(cfg, &auth.Token{AccessToken: "replacement", Expiry: time.Now().Add(time.Hour)})
				} else {
					err = auth.RemoveToken(r.Context(), cfg)
				}
				if err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			_, err := NewClient(cfg, false).Post(t.Context(), "/write", nil)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 {
				t.Error("expected session change to stop POST with 401")
			}
			saved, err := auth.LoadToken(cfg)
			if change == "logout" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Error("logout reversed")
				}
			} else if err != nil || saved.AccessToken != "replacement" {
				t.Error("login overwritten")
			}
		})
	}
}

type replayBody func() error

func (prepare replayBody) MarshalJSON() ([]byte, error) {
	return []byte("{}"), prepare()
}

func TestDo_401SessionAtReplay(t *testing.T) {
	for _, change := range []string{"login", "logout", "during dispatch"} {
		t.Run(change, func(t *testing.T) {
			cfg := saveTestToken(t, "old")
			other := saveTestToken(t, "other")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var posts, refreshes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					refreshes.Add(1)
					fmt.Fprint(w, `{"access_token":"fresh","expires_in":3600}`)
					return
				}
				if posts.Add(1) == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if change != "during dispatch" {
					t.Error("replayed POST after session change")
					return
				}
				if err := auth.RemoveToken(ctx, other); err != nil {
					t.Errorf("independent logout failed: %v", err)
				}
				wait, stop := context.WithTimeout(ctx, 100*time.Millisecond)
				defer stop()
				if err := auth.RemoveToken(wait, cfg); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("logout during replay = %v, want lock timeout", err)
				}
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			body := replayBody(func() error {
				if posts.Load() == 0 {
					return nil
				}
				if tok, err := auth.LoadToken(cfg); err != nil || tok.AccessToken != "fresh" {
					t.Fatal("expected refresh to finish before replay")
				}
				switch change {
				case "login":
					return auth.SaveNewSessionToken(ctx, cfg, &auth.Token{AccessToken: "fresh", Expiry: time.Now().Add(time.Hour)})
				case "logout":
					return auth.RemoveToken(ctx, cfg)
				}
				return nil
			})
			_, err := NewClient(cfg, false).Post(ctx, "/write", body)
			if change == "during dispatch" {
				if err != nil || posts.Load() != 2 || refreshes.Load() != 1 {
					t.Fatalf("replay = %v, posts = %d, refreshes = %d", err, posts.Load(), refreshes.Load())
				}
				if err := auth.RemoveToken(ctx, cfg); err != nil {
					t.Errorf("lock not released: %v", err)
				}
				return
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 || posts.Load() != 1 || refreshes.Load() != 1 {
				t.Errorf("session change = %v, posts = %d, refreshes = %d", err, posts.Load(), refreshes.Load())
			}
		})
	}
}

func TestDo_RedactsBasicCredentials(t *testing.T) {
	for _, tc := range []struct{ name, id, format, want string }{
		{"header", "a", "%s", "API error 403"},
		{"escaped", "ab", `{"error":"invalid_scope","error_description":%q}`, "API error 403: [invalid_scope]"},
		{"base64url", "abc", `{"errors":[{"code":"denied","message":%q}]}`, "API error 403"},
		{"encoded header", "abcd", "%s", "API error 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: tc.id, ClientSecret: "???~~~+secret"}
			if err := auth.SaveToken(cfg, &auth.Token{AccessToken: "old", RefreshToken: "refresh"}); err != nil {
				t.Fatal(err)
			}
			credentials := []byte(tc.id + ":" + cfg.ClientSecret)
			header := "Basic " + base64.StdEncoding.EncodeToString(credentials)
			reflected := header
			switch tc.name {
			case "escaped":
				reflected = url.QueryEscape(header)
			case "base64url":
				reflected = base64.RawURLEncoding.EncodeToString(credentials)
			case "encoded header":
				reflected = base64.StdEncoding.EncodeToString([]byte(header))
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					if r.Header.Get("Authorization") != header {
						t.Error("missing Basic credentials on refresh")
					}
					fmt.Fprint(w, `{"access_token":"fresh","expires_in":3600}`)
					return
				}
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprintf(w, tc.format, reflected)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			err := checkPrivateError(t, func() error {
				_, err := NewClient(cfg, true).Get(t.Context(), "/", nil)
				var e *APIError
				if errors.As(err, &e) {
					output.PrintError(os.Stderr, e.Error(), e.StatusCode, e.Operation, e.Errors, e.RawResponse)
				}
				return err
			}, reflected, cfg.ClientSecret)
			var e *APIError
			if !errors.As(err, &e) || e.StatusCode != 403 || e.RawResponse != "" || strings.TrimSpace(e.Error()) != tc.want {
				t.Error("expected sanitized 403 preserving any scope code")
			}
		})
	}
}

func TestDo_ResponseCredentials(t *testing.T) {
	for _, tc := range []struct {
		name       string
		replay     bool
		status     int
		body, want string
	}{
		{"authorization wording", false, 403, `{"errors":[{"code":"denied","message":"Authorization failed for this account"}]}`, "[denied] Authorization failed for this account"},
		{"basic wording", true, 400, `{"errors":[{"code":"plan","message":"Basic plan does not allow this operation"}]}`, "[plan] Basic plan does not allow this operation"},
		{"retry header", false, 429, `{"errors":[{"code":"limit","message":"slow down"}]}`, "slow down"},
		{"uri", false, 400, `{"error":"invalid","error_uri":"https://example.test"}`, "see https://example.test"},
		{"forbidden", false, 403, `{"errors":[{"code":"account_is_disabled","message":"disabled"}]}`, "[account_is_disabled] disabled"},
		{"replay", true, 400, `{"errors":[{"code":"invalid","message":"bad request"}]}`, "[invalid] bad request"},
		{"old", true, 422, "rejected 987654", "API error 422"},
		{"old refresh", true, 404, "test-refresh", "API error 404"},
		{"new", true, 500, "private-new", "API error 500"},
		{"rotated", true, 400, `{"error":"invalid_scope","error_description":"private-rotated"}`, "[invalid_scope]"},
		{"secret", false, 403, "private-secret", "API error 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, "987654")
			cfg.ClientSecret = "private-secret"
			if tc.name == "uri" {
				cfg = saveTestToken(t, "see")
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					fmt.Fprint(w, `{"access_token":"private-new","refresh_token":"private-rotated","expires_in":3600}`)
					return
				}
				if tc.replay && r.Header.Get("Authorization") == "Bearer 987654" {
					w.WriteHeader(401)
					return
				}
				if tc.status == 429 {
					w.Header().Set("Retry-After", "987654")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			err := checkPrivateError(t, func() error { _, err := NewClient(cfg, true).Post(t.Context(), "/", nil); return err }, "987654", "test-refresh")
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("missing %s", tc.want)
			}
		})
	}
}

func TestDo_RedactsExpiredCredentials(t *testing.T) {
	for _, status := range []int{403, 429} {
		for _, old := range []string{"789123", "456789"} {
			cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
			if err := auth.SaveToken(cfg, &auth.Token{AccessToken: "789123", RefreshToken: "456789"}); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					fmt.Fprint(w, `{"access_token":"fresh","refresh_token":"rotated","expires_in":3600}`)
					return
				}
				if r.Header.Get("Authorization") != "Bearer fresh" {
					t.Error("expected refreshed token")
				}
				if status == 429 {
					w.Header().Set("Retry-After", old)
				}
				w.WriteHeader(status)
				if status == 403 {
					fmt.Fprintf(w, `{"errors":[{"code":"invalid","message":%q}]}`, old)
				} else {
					fmt.Fprint(w, `{"errors":[{"code":"limit","message":"slow down"}]}`)
				}
			}))
			cfg.BaseURL = srv.URL
			restore := auth.OverrideTokenURL(srv.URL + "/token")
			err := checkPrivateError(t, func() error {
				defer srv.Close()
				defer restore()
				_, err := NewClient(cfg, true).Post(t.Context(), "/", nil)
				return err
			}, "789123", "456789")
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != status || apiErr.RawResponse != "" {
				t.Fatal("expected sanitized error")
			}
		}
	}
}

func TestDo_RedactsEncodedResponses(t *testing.T) {
	for _, tc := range []struct {
		body string
		safe bool
	}{
		{`{"detail":"token-with-\u0026-secret"}`, false},
		{`{"nested":[{"token-with-\u0026-secret":1}]}`, false},
		{`{"detail":"token-with-%26-secret"}`, false},
		{`{"error":"invalid","extra":"token-with-\u0026-secret"}`, false},
		{`{"detail":"token-with-\u0026-secret"`, false},
		{"rejected token-with-%26-secret", false},
		{"100% rejected token-with-%26-secret", false},
		{`{"detail":"ordinary message"}`, true},
		{"not found", true},
	} {
		cfg := saveTestToken(t, "valid")
		cfg.ClientSecret = "token-with-&-secret"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(400)
			fmt.Fprint(w, tc.body)
		}))
		cfg.BaseURL = srv.URL
		err := checkPrivateError(t, func() error {
			defer srv.Close()
			_, err := NewClient(cfg, true).Get(t.Context(), "/", nil)
			return err
		}, cfg.ClientSecret, `token-with-\u0026-secret`, "token-with-%26-secret")
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 400 {
			t.Fatal("expected 400")
		}
		if tc.safe && apiErr.RawResponse != tc.body {
			t.Error("lost safe response")
		}
		if !tc.safe && (apiErr.RawResponse != "" || len(apiErr.Errors) > 0) {
			t.Error("retained encoded credentials")
		}
	}
}

func TestDo_DecodedResponseSecrets(t *testing.T) {
	const old = "rotated-&-secret"
	const nested = `{"detail":"rotated-\u0026-secret"}`
	message, err := json.Marshal(nested)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"query", "reason=" + url.QueryEscape(nested), ""},
		{"embedded", fmt.Sprintf(`{"errors":[{"code":"invalid","message":%s}]}`, message), ""},
		{"bom", "\ufeff" + nested, ""},
		{"mixed", "100% used, see /help%20center", "100% used, see /help%20center"},
		{"oauth", `{"error":"quota","error_description":"100% used","error_uri":"/help%20center"}`, "[quota] 100% used (see /help%20center)"},
		{"plain", "[quota] limit reached", "[quota] limit reached"},
		{"bom safe", "\ufeff" + `{"errors":[{"code":"quota","message":"limit reached"}]}`, "[quota] limit reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
			if err := auth.SaveToken(cfg, &auth.Token{AccessToken: "old-access", RefreshToken: old}); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					fmt.Fprint(w, `{"access_token":"fresh","refresh_token":"new-refresh","expires_in":3600}`)
					return
				}
				w.WriteHeader(403)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			err := checkPrivateError(t, func() error {
				_, err := NewClient(cfg, true).Post(t.Context(), "/", nil)
				var e *APIError
				if errors.As(err, &e) {
					output.PrintError(os.Stderr, e.Error(), e.StatusCode, e.Operation, e.Errors, e.RawResponse)
				}
				return err
			}, "rotated-")
			var e *APIError
			if !errors.As(err, &e) || e.StatusCode != 403 {
				t.Fatal("expected 403")
			}
			if tc.want == "" {
				if len(e.Errors) != 0 || e.RawResponse != "" || err.Error() != "API error 403" {
					t.Error("retained encoded credential")
				}
			} else if err.Error() != "API error 403: "+tc.want {
				t.Error("lost safe error detail")
			}
		})
	}
}

func TestDo_401ReusesSameAccessToken(t *testing.T) {
	for _, rotate := range []bool{false, true} {
		cfg := saveTestToken(t, "same")
		var posts, refreshes atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				refreshes.Add(1)
				if rotate {
					fmt.Fprint(w, `{"access_token":"same","refresh_token":"rotated","expires_in":7200}`)
				} else {
					fmt.Fprint(w, `{"access_token":"same","expires_in":7200}`)
				}
				return
			}
			if r.Header.Get("Authorization") != "Bearer same" {
				t.Error("unexpected token")
			}
			if posts.Add(1) == 1 {
				saved, err := auth.LoadToken(cfg)
				if err != nil {
					t.Error(err)
					return
				}
				saved.Expiry = time.Now()
				data, err := json.Marshal(saved)
				if err != nil {
					t.Error(err)
					return
				}
				if err := os.WriteFile(auth.TokenPath(cfg), data, 0600); err != nil {
					t.Error(err)
					return
				}
				if _, _, err := auth.GetValidToken(r.Context(), cfg); err != nil {
					t.Error(err)
					return
				}
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, "ok")
		}))
		cfg.BaseURL = srv.URL
		restore := auth.OverrideTokenURL(srv.URL + "/token")
		body, err := NewClient(cfg, false).Post(t.Context(), "/", nil)
		restore()
		srv.Close()
		if err != nil || string(body) != "ok" || posts.Load() != 2 || refreshes.Load() != 1 {
			t.Errorf("rotate=%t posts=%d refreshes=%d, want 2 posts and 1 refresh", rotate, posts.Load(), refreshes.Load())
		}
	}
}

func TestContainsSecret_ShortToken(t *testing.T) {
	if containsSecret("仕訳Aの金額Bが不正です", []string{"AB"}) {
		t.Error("matched across Japanese text")
	}
	for _, s := range []string{
		"Bearer x\u200byz", "Bearer x<wbr>yz", "Bearer x\x00yz", "Bearer x%7\u200b9z",
		"Bearer x\u034fyz", "Bearer x\ufe0fyz", "Bearer x\U000e0100yz", "Bearer x\u3164yz",
		"Bearer x\u115f\u1160\u17b4\u17b5\u180b\u180c\u180d\u180e\u2800\uffa0yz",
	} {
		if !containsSecret(s, []string{"xyz"}) {
			t.Errorf("missed short token in %q", s)
		}
	}
	if !containsSecret("clé\u034f\u20ddtest", []string{"clétest"}) {
		t.Error("missed non-ASCII secret split by combining marks")
	}
	for _, s := range []string{"fix yz", "fix\tyz", "fix\nyz", "fix\u034f yz"} {
		if containsSecret(s, []string{"xyz"}) {
			t.Errorf("matched across a word boundary in %q", s)
		}
	}
	if containsSecret("100% used, see /help%20center", []string{"d,s", "e/h", "pce"}) {
		t.Error("compaction caused a short token match")
	}
	if !containsSecret("see %41", []string{"A"}) {
		t.Error("missed an encoded short token")
	}
	if !containsSecret("detail="+base64.StdEncoding.EncodeToString([]byte(":A")), []string{"A"}) {
		t.Error("missed a prefixed one-byte token in Base64")
	}
}

func TestContainsSecret_Bounds(t *testing.T) {
	secrets := []string{"absent"}
	for _, n := range []int{5, 6} {
		value := "%" + strings.Repeat("25", n-1) + "41 "
		if containsSecret(value, secrets) != (n > 5) {
			t.Errorf("unexpected result at depth %d", n)
		}
	}
	values := make([]string, 256)
	for i := range values {
		values[i] = fmt.Sprint(i)
	}
	for _, n := range []int{255, 256} {
		body, err := json.Marshal(values[:n])
		if err != nil {
			t.Fatal(err)
		}
		if containsSecret(string(body), secrets) != (n > 255) {
			t.Errorf("unexpected result for %d strings", n)
		}
	}
}

func TestDo_401ReusesRefreshedGeneration(t *testing.T) {
	for _, tc := range []struct {
		name             string
		mixed, identical bool
	}{
		{"shorter concurrent 401", false, false},
		{"shorter after expiry", true, false},
		{"identical concurrent 401", false, true},
		{"identical after expiry", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, "same")
			initial, err := auth.LoadToken(cfg)
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var posts, refreshes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					refreshes.Add(1)
					if tc.identical {
						fmt.Fprintf(w, `{"access_token":"same","expiry":%q}`, initial.Expiry.Format(time.RFC3339Nano))
					} else {
						fmt.Fprint(w, `{"access_token":"same","expires_in":600}`)
					}
					return
				}
				switch posts.Add(1) {
				case 1:
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
					w.WriteHeader(http.StatusUnauthorized)
				case 2:
					if !tc.mixed {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					fmt.Fprint(w, "ok")
				default:
					fmt.Fprint(w, "ok")
				}
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			client := NewClient(cfg, false)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			post := func() error {
				body, err := client.Post(ctx, "/write", nil)
				if err == nil && string(body) != "ok" {
					return errors.New("missing successful replay")
				}
				return err
			}
			result := make(chan error, 1)
			go func() { result <- post() }()
			select {
			case <-entered:
			case err := <-result:
				t.Fatalf("first request ended early: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			wantPosts := int32(4)
			if tc.mixed {
				wantPosts = 3
				expired := *initial
				expired.Expiry = time.Now()
				data, err := json.Marshal(expired)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(auth.TokenPath(cfg), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := post(); err != nil {
				t.Error(err)
			}
			close(release)
			if err := <-result; err != nil {
				t.Error(err)
			}
			if posts.Load() != wantPosts || refreshes.Load() != 1 {
				t.Errorf("posts=%d refreshes=%d, want %d and 1", posts.Load(), refreshes.Load(), wantPosts)
			}
			saved, err := auth.LoadToken(cfg)
			if err != nil || saved.SessionID != initial.SessionID || saved.AccessToken != initial.AccessToken || saved.RefreshToken != initial.RefreshToken || saved.IsExpired() {
				t.Fatal("unexpected saved credentials")
			}
			if initial.Generation != 1 || saved.Generation != 2 {
				t.Errorf("generation %d -> %d, want 1 -> 2", initial.Generation, saved.Generation)
			}
			if tc.identical && !saved.Expiry.Equal(initial.Expiry) || !tc.identical && !saved.Expiry.Before(initial.Expiry) {
				t.Error("unexpected saved expiry")
			}
		})
	}
}

func TestDo_401ReusesShorterLegacyExpiry(t *testing.T) {
	cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
	legacy := auth.Token{SessionID: "session", AccessToken: "same", RefreshToken: "same-refresh", Expiry: time.Now().Add(time.Hour)}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auth.TokenPath(cfg), data, 0600); err != nil {
		t.Fatal(err)
	}
	saved, _, err := auth.GetValidToken(t.Context(), cfg)
	if err != nil || saved.Generation != 1 {
		t.Fatal("expected legacy session to start at generation 1")
	}
	rejected := *saved
	rejected.Expiry = saved.Expiry.Add(time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected refresh for shorter valid expiry")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()
	defer auth.OverrideTokenURL(srv.URL)()
	reused, _, err := auth.RefreshIfNeeded(t.Context(), cfg, &rejected)
	if err != nil || reused.Generation != 1 || !reused.Expiry.Equal(saved.Expiry) {
		t.Fatal("shorter valid expiry not reused")
	}
}

func TestDo_RedactsHTMLAfterRefresh(t *testing.T) {
	for _, encoded := range []string{
		"new&#43;token&#x2f;&#61;", "refresh&amp;value",
		url.QueryEscape("new&#x2b;token/="), `refresh\u0026#38;value`,
	} {
		cfg := saveTestToken(t, "old")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				fmt.Fprint(w, `{"access_token":"new+token/=","refresh_token":"refresh&value","expires_in":3600}`)
				return
			}
			if r.Header.Get("Authorization") == "Bearer old" {
				w.WriteHeader(401)
				return
			}
			if r.Header.Get("Authorization") != "Bearer new+token/=" {
				t.Error("unexpected replay token")
			}
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(403)
			fmt.Fprintf(w, "<p>%s</p>", encoded)
		}))
		cfg.BaseURL = srv.URL
		restore := auth.OverrideTokenURL(srv.URL + "/token")
		err := checkPrivateError(t, func() error {
			defer srv.Close()
			defer restore()
			_, err := NewClient(cfg, true).Get(t.Context(), "/", nil)
			var e *APIError
			if errors.As(err, &e) {
				output.PrintError(os.Stderr, e.Error(), e.StatusCode, e.Operation, e.Errors, e.RawResponse)
			}
			return err
		}, "new+token/=", "refresh&value", "new&#", "refresh&amp;", "new%26", "refresh\\u0026")
		var e *APIError
		if !errors.As(err, &e) || e.RawResponse != "" || len(e.Errors) != 0 || err.Error() != "API error 403" {
			t.Error("expected status only")
		}
	}
}

func TestDo_ReadOnlyLegacyToken(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/token" {
			t.Error("unexpected refresh")
			w.WriteHeader(400)
			return
		}
		if r.Header.Get("Authorization") != "Bearer old" {
			t.Error("unexpected token")
		}
		if r.URL.Path == "/denied" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	defer auth.OverrideTokenURL(srv.URL + "/token")()
	cfg.BaseURL = srv.URL
	data, err := json.Marshal(auth.Token{AccessToken: "old", RefreshToken: "opaque", Expiry: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	path := auth.TokenPath(cfg)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.ConfigDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(cfg.ConfigDir, 0700); err != nil {
			t.Error(err)
		}
	})
	client := NewClient(cfg, false)
	body, err := client.Get(t.Context(), "/", nil)
	if err != nil || string(body) != "ok" {
		t.Errorf("read-only GET failed: %v", err)
	}
	_, err = client.Get(t.Context(), "/denied", nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 || requests.Load() != 2 {
		t.Error("expected 401 without refresh or replay")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(data) {
		t.Error("read-only token changed")
	}
	if _, err := os.Stat(path + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Error("unexpected lock file")
	}
}

func TestDo_Base64ErrorFields(t *testing.T) {
	quoted := base64.StdEncoding.EncodeToString([]byte(`"Bearer new+token/="`))
	const path = "https://example.com/v1/"
	for _, tc := range []struct {
		name, token, message string
		redact               bool
	}{
		{"URL path", "new+token/=", "https://example.com/x/" + quoted, true},
		{"folded", "A", "Ok\r\nE=", true},
		{"standard slash", "new+token/=", base64.StdEncoding.EncodeToString([]byte("x?é:new+token/=")), true},
		{"safe URL", "new+token/=", "https://example.com/x/guide", false},
		{"words", "xyz", "fix\r\nyz", false},
		{"space", "A", "Ok E=", false},
		{"escaped path slash", "new+token/=", path + "eD%2FDqTpuZXcrdG9rZW4vPQ==", true},
		{"literal path slash", "new+token/=", path + "eD/DqTpuZXcrdG9rZW4vPQ==", true},
		{"context before fold", "A", "reason\r\nOk\r\nE=", true},
		{"ordinary lines", "_", "not\r\nfound", false},
		{"ordinary link", "_", path + "help", false},
		{"ordinary sentence", "_", "request failed. see help", false},
		{"repeated attempts", "new+token/=", strings.Repeat("YWFh.", 1025), true},
		{"large candidate", "new+token/=", strings.Repeat("a", 300000), true},
	} {
		for _, format := range []string{"structured", "raw"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				cfg := saveTestToken(t, tc.token)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusForbidden)
					if format == "raw" {
						fmt.Fprint(w, tc.message)
						return
					}
					fmt.Fprintf(w, `{"errors":[{"code":"denied","message":%q}]}`, tc.message)
				}))
				defer srv.Close()
				cfg.BaseURL = srv.URL
				_, err := NewClient(cfg, false).Get(t.Context(), "/", nil)
				var e *APIError
				if !errors.As(err, &e) || e.StatusCode != http.StatusForbidden {
					t.Fatal("expected 403")
				}
				if tc.redact {
					if len(e.Errors) != 0 || e.RawResponse != "" || e.Error() != "API error 403" {
						t.Error("403 retained encoded credentials")
					}
				} else if format == "raw" {
					if e.RawResponse != tc.message {
						t.Error("safe raw response discarded")
					}
				} else if len(e.Errors) != 1 || e.Errors[0].Message != tc.message {
					t.Error("safe error message discarded")
				}
			})
		}
	}
}

func TestParseErrorResponse_SharedScanLimits(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"duplicate decodes", strings.Repeat("YWFh.", 600)},
		{"invalid decodes", strings.Repeat("AA-+.", 600)},
		{"total bytes", strings.Repeat("!", 140000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := fmt.Sprintf(`{"code":"denied","message":%q}`, tc.message)
			parse := func(details string) *APIError {
				return parseErrorResponse(403, []byte(`{"errors":[`+details+`]}`), responseSecrets{"sensitive"})
			}
			if e := parse(detail); len(e.Errors) != 1 || e.Errors[0].Message != tc.message {
				t.Error("discarded a safe detail within the scan limits")
			}
			if e := parse(detail + "," + detail); e.Error() != "API error 403" || len(e.Errors) != 0 || e.RawResponse != "" {
				t.Error("retained details after exceeding the shared scan limit")
			}
		})
	}
}

func TestDo_RedactsSplitCredentials(t *testing.T) {
	const structured = "application/json"
	quoted := base64.StdEncoding.EncodeToString([]byte(`"Bearer new+token/="`))
	for _, tc := range []struct {
		name, media, body string
		safe              bool
	}{
		{"html", "text/html; charset=utf-8", "new&#43;<wbr>token/=", false},
		{"xml", "application/xml", "proxy failure", false},
		{"missing type", "text/plain", "proxy <!-- comment --> <div>failure</div>", false},
		{"tag", structured, "new&#43;<wbr>token/=", false},
		{"grapheme joiner", structured, "new+to\u034fken/=", false},
		{"variation selector", structured, "old-\ufe0ftoken", false},
		{"hangul filler", structured, "new+to\u3164ken/=", false},
		{"split percent", structured, "new%2\nBtoken/=", false},
		{"split entity", structured, "new&#4\n3;token/=", false},
		{"split escape", structured, "new\\u00<wbr>2\u200bbtoken/=", false},
		{"comment", structured, "o<!--hidden-->ld-token", false},
		{"split", structured, "new+to\n k\u200ben/=", false},
		{"span", structured, "ref<span>resh</span>&amp;value", false},
		{"base64", structured, base64.StdEncoding.EncodeToString([]byte("Bearer new+token/=")), false},
		{"base64url", structured, base64.RawURLEncoding.EncodeToString([]byte("old-token")), false},
		{"quoted", structured, quoted, false},
		{"prefixed", structured, "trace=" + base64.RawURLEncoding.EncodeToString([]byte("???id: old-token!")), false},
		{"nested", structured, base64.StdEncoding.EncodeToString([]byte("payload=" + quoted)), false},
		{"escaped in base64", structured, base64.RawStdEncoding.EncodeToString([]byte("value=refresh%26value")), false},
		{"inequality", "text/plain", "a < b", true},
		{"quota", "text/plain", "[quota] limit reached", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saveTestToken(t, "old-token")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					fmt.Fprint(w, `{"access_token":"new+token/=","refresh_token":"refresh&value","expires_in":3600}`)
					return
				}
				if r.Header.Get("Authorization") == "Bearer old-token" {
					w.WriteHeader(401)
					return
				}
				w.Header().Set("Content-Type", tc.media)
				w.WriteHeader(403)
				if tc.media == structured {
					fmt.Fprintf(w, `{"errors":[{"code":"denied","message":%q}]}`, tc.body)
					return
				}
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			defer auth.OverrideTokenURL(srv.URL + "/token")()
			cfg.BaseURL = srv.URL
			err := checkPrivateError(t, func() error {
				_, err := NewClient(cfg, true).Get(t.Context(), "/", nil)
				var e *APIError
				if errors.As(err, &e) {
					output.PrintError(os.Stderr, e.Error(), e.StatusCode, e.Operation, e.Errors, e.RawResponse)
				}
				return err
			}, "old-token", "new+token/=", "refresh&value", "denied")
			var e *APIError
			if !errors.As(err, &e) || e.StatusCode != 403 {
				t.Fatal("expected 403")
			}
			if tc.safe {
				if e.RawResponse != tc.body {
					t.Error("safe text discarded")
				}
			} else if e.RawResponse != "" || len(e.Errors) != 0 || err.Error() != "API error 403" {
				t.Error("expected status only")
			}
		})
	}
}
