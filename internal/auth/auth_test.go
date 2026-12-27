package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/beatinaniwa/mf-cli/internal/config"
	"github.com/gofrs/flock"
)

// ---------------------------------------------------------------------------
// oauth.go tests
// ---------------------------------------------------------------------------

func TestGenerateCodeVerifier_Length(t *testing.T) {
	v, err := GenerateCodeVerifier()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 32 bytes base64url-encoded without padding → 43 characters
	if len(v) != 43 {
		t.Errorf("expected length 43, got %d (%q)", len(v), v)
	}
}

func TestGenerateCodeVerifier_Uniqueness(t *testing.T) {
	v1, err := GenerateCodeVerifier()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	v2, err := GenerateCodeVerifier()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if v1 == v2 {
		t.Error("two generated verifiers should differ")
	}
}

func TestGenerateCodeChallenge_Deterministic(t *testing.T) {
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	// Expected: SHA256 of verifier → base64url
	h := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(h[:])

	got := GenerateCodeChallenge(verifier)
	if got != want {
		t.Errorf("challenge mismatch:\n  got  %q\n  want %q", got, want)
	}
}

func TestGenerateCodeChallenge_DifferentInputs(t *testing.T) {
	c1 := GenerateCodeChallenge("verifier-a")
	c2 := GenerateCodeChallenge("verifier-b")
	if c1 == c2 {
		t.Error("different verifiers should produce different challenges")
	}
}

func TestGenerateState_Length(t *testing.T) {
	s, err := GenerateState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// 16 bytes hex-encoded → 32 characters
	if len(s) != 32 {
		t.Errorf("expected length 32, got %d (%q)", len(s), s)
	}
}

func TestGenerateState_Uniqueness(t *testing.T) {
	s1, err := GenerateState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	s2, err := GenerateState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s1 == s2 {
		t.Error("two generated states should differ")
	}
}

func TestBuildAuthURL_Parameters(t *testing.T) {
	cfg := &config.Config{
		ClientID: "test-client-id",
		AuthPort: 9999,
	}
	challenge := "test-challenge"
	state := "test-state"
	scopes := []string{"scope.a", "scope.b"}

	rawURL := BuildAuthURL(cfg, challenge, state, scopes)

	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("invalid URL: %v", err)
	}

	tests := []struct {
		param string
		want  string
	}{
		{"response_type", "code"},
		{"client_id", "test-client-id"},
		{"redirect_uri", "http://127.0.0.1:9999/callback"},
		{"scope", "scope.a scope.b"},
		{"code_challenge", "test-challenge"},
		{"code_challenge_method", "S256"},
		{"state", "test-state"},
	}

	for _, tt := range tests {
		t.Run(tt.param, func(t *testing.T) {
			got := u.Query().Get(tt.param)
			if got != tt.want {
				t.Errorf("param %q = %q, want %q", tt.param, got, tt.want)
			}
		})
	}

	if !strings.HasPrefix(rawURL, authorizationURL+"?") {
		t.Errorf("URL should start with %s?, got %s", authorizationURL, rawURL)
	}
}

func TestExchangeCode_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
			t.Errorf("expected content-type application/x-www-form-urlencoded, got %s", ct)
		}

		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))

		if vals.Get("grant_type") != "authorization_code" {
			t.Errorf("expected grant_type=authorization_code, got %s", vals.Get("grant_type"))
		}
		if vals.Get("code") != "test-code" {
			t.Errorf("expected code=test-code, got %s", vals.Get("code"))
		}
		if vals.Get("code_verifier") != "test-verifier" {
			t.Errorf("expected code_verifier=test-verifier, got %s", vals.Get("code_verifier"))
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token":  "new-access-token",
			"refresh_token": "new-refresh-token",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{
		ClientID: "test-client",
		AuthPort: 8089,
	}

	token, err := ExchangeCode(context.Background(), cfg, "test-code", "test-verifier")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if token.AccessToken != "new-access-token" {
		t.Errorf("access_token = %q, want %q", token.AccessToken, "new-access-token")
	}
	if token.RefreshToken != "new-refresh-token" {
		t.Errorf("refresh_token = %q, want %q", token.RefreshToken, "new-refresh-token")
	}
	if token.TokenType != "Bearer" {
		t.Errorf("token_type = %q, want %q", token.TokenType, "Bearer")
	}
	if token.Expiry.IsZero() {
		t.Error("expected Expiry to be set via SetExpiryFromExpiresIn")
	}
}

func TestExchangeCode_WithClientSecret_UsesBasicAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok {
			t.Fatal("expected Basic Auth header to be set when ClientSecret is provided")
		}
		if user != "my-client-id" {
			t.Errorf("basic auth user = %q, want %q", user, "my-client-id")
		}
		if pass != "my-client-secret" {
			t.Errorf("basic auth pass = %q, want %q", pass, "my-client-secret")
		}

		// client_id must NOT be in the form body when using Basic Auth.
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		if vals.Get("client_id") != "" {
			t.Error("client_id should not be in form body when using Basic Auth")
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token":  "tok",
			"refresh_token": "ref",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{
		ClientID:     "my-client-id",
		ClientSecret: "my-client-secret",
		AuthPort:     8089,
	}

	_, err := ExchangeCode(context.Background(), cfg, "code", "verifier")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExchangeCode_WithoutClientSecret_NoBasicAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, ok := r.BasicAuth()
		if ok {
			t.Fatal("expected no Basic Auth header when ClientSecret is empty")
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token":  "tok",
			"refresh_token": "ref",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{
		ClientID: "my-client-id",
		AuthPort: 8089,
	}

	_, err := ExchangeCode(context.Background(), cfg, "code", "verifier")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestExchangeCode_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{
		ClientID: "c",
		AuthPort: 8089,
	}

	_, err := ExchangeCode(context.Background(), cfg, "bad-code", "verifier")
	if err == nil {
		t.Fatal("expected error for non-200 response")
	}
	if !strings.Contains(err.Error(), "status 400") {
		t.Errorf("error should contain status 400, got: %v", err)
	}
}

// ---------------------------------------------------------------------------
// token.go tests
// ---------------------------------------------------------------------------

func TestSetExpiryFromExpiresIn_SetsExpiry(t *testing.T) {
	tok := &Token{ExpiresIn: 3600}
	before := time.Now()
	tok.SetExpiryFromExpiresIn()
	after := time.Now()

	if tok.Expiry.IsZero() {
		t.Fatal("Expiry should be set")
	}

	expectedMin := before.Add(3600 * time.Second)
	expectedMax := after.Add(3600 * time.Second)
	if tok.Expiry.Before(expectedMin) || tok.Expiry.After(expectedMax) {
		t.Errorf("Expiry %v not in expected range [%v, %v]", tok.Expiry, expectedMin, expectedMax)
	}
}

func TestSetExpiryFromExpiresIn_DoesNotOverwriteExistingExpiry(t *testing.T) {
	fixedTime := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	tok := &Token{
		ExpiresIn: 3600,
		Expiry:    fixedTime,
	}
	tok.SetExpiryFromExpiresIn()
	if !tok.Expiry.Equal(fixedTime) {
		t.Errorf("Expiry should not change when already set; got %v, want %v", tok.Expiry, fixedTime)
	}
}

func TestSetExpiryFromExpiresIn_ZeroExpiresIn(t *testing.T) {
	tok := &Token{ExpiresIn: 0}
	tok.SetExpiryFromExpiresIn()
	if !tok.Expiry.IsZero() {
		t.Errorf("Expiry should remain zero when ExpiresIn is 0, got %v", tok.Expiry)
	}
}

func TestIsExpired(t *testing.T) {
	tests := []struct {
		name    string
		expiry  time.Time
		expired bool
	}{
		{
			name:    "far_future_not_expired",
			expiry:  time.Now().Add(1 * time.Hour),
			expired: false,
		},
		{
			name:    "far_past_expired",
			expiry:  time.Now().Add(-1 * time.Hour),
			expired: true,
		},
		{
			name:    "within_30s_buffer_expired",
			expiry:  time.Now().Add(10 * time.Second),
			expired: true,
		},
		{
			name:    "exactly_at_buffer_boundary_expired",
			expiry:  time.Now().Add(30 * time.Second),
			expired: true,
		},
		{
			name:    "just_beyond_buffer_not_expired",
			expiry:  time.Now().Add(60 * time.Second),
			expired: false,
		},
		{
			name:    "zero_time_expired",
			expiry:  time.Time{},
			expired: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok := &Token{Expiry: tt.expiry}
			got := tok.IsExpired()
			if got != tt.expired {
				t.Errorf("IsExpired() = %v, want %v (expiry=%v, now=%v)",
					got, tt.expired, tt.expiry, time.Now())
			}
		})
	}
}

func TestTokenPath(t *testing.T) {
	cfg := &config.Config{ConfigDir: "/tmp/mf-test"}
	got := TokenPath(cfg)
	want := filepath.Join("/tmp/mf-test", "token.json")
	if got != want {
		t.Errorf("TokenPath() = %q, want %q", got, want)
	}
}

func TestSaveToken_CreatesFileWith0600(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{ConfigDir: dir}

	tok := &Token{
		AccessToken:  "at",
		RefreshToken: "rt",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(1 * time.Hour),
		Scopes:       []string{"scope.a"},
	}

	if err := SaveToken(cfg, tok); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	info, err := os.Stat(TokenPath(cfg))
	if err != nil {
		t.Fatalf("stat token file: %v", err)
	}
	perm := info.Mode().Perm()
	if perm != 0600 {
		t.Errorf("file permissions = %o, want 0600", perm)
	}
}

func TestSaveToken_LoadToken_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{ConfigDir: dir}

	expiry := time.Now().Add(1 * time.Hour).Truncate(time.Second)

	original := &Token{
		AccessToken:  "access-123",
		RefreshToken: "refresh-456",
		TokenType:    "Bearer",
		Expiry:       expiry,
		Scopes:       []string{"scope.read", "scope.write"},
	}

	if err := SaveToken(cfg, original); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	loaded, err := LoadToken(cfg)
	if err != nil {
		t.Fatalf("LoadToken failed: %v", err)
	}

	if loaded.AccessToken != original.AccessToken {
		t.Errorf("AccessToken = %q, want %q", loaded.AccessToken, original.AccessToken)
	}
	if loaded.RefreshToken != original.RefreshToken {
		t.Errorf("RefreshToken = %q, want %q", loaded.RefreshToken, original.RefreshToken)
	}
	if loaded.TokenType != original.TokenType {
		t.Errorf("TokenType = %q, want %q", loaded.TokenType, original.TokenType)
	}
	if !loaded.Expiry.Equal(original.Expiry) {
		t.Errorf("Expiry = %v, want %v", loaded.Expiry, original.Expiry)
	}
	if len(loaded.Scopes) != len(original.Scopes) {
		t.Fatalf("Scopes length = %d, want %d", len(loaded.Scopes), len(original.Scopes))
	}
	for i, s := range loaded.Scopes {
		if s != original.Scopes[i] {
			t.Errorf("Scopes[%d] = %q, want %q", i, s, original.Scopes[i])
		}
	}
}

func TestLoadToken_FileNotFound(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{ConfigDir: dir}

	_, err := LoadToken(cfg)
	if err == nil {
		t.Fatal("expected error when token file does not exist")
	}
}

func TestSaveToken_CreatesConfigDir(t *testing.T) {
	dir := t.TempDir()
	nestedDir := filepath.Join(dir, "nested", "config")
	cfg := &config.Config{ConfigDir: nestedDir}

	tok := &Token{AccessToken: "a", RefreshToken: "r", TokenType: "Bearer"}
	if err := SaveToken(cfg, tok); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	if _, err := os.Stat(nestedDir); err != nil {
		t.Errorf("config directory should be created: %v", err)
	}
}

func TestRefreshAccessToken_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}

		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))

		if vals.Get("grant_type") != "refresh_token" {
			t.Errorf("grant_type = %q, want refresh_token", vals.Get("grant_type"))
		}
		if vals.Get("refresh_token") != "old-refresh" {
			t.Errorf("refresh_token = %q, want old-refresh", vals.Get("refresh_token"))
		}
		if vals.Get("client_id") != "client-123" {
			t.Errorf("client_id = %q, want client-123", vals.Get("client_id"))
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token": "new-access",
			"token_type":   "Bearer",
			"expires_in":   7200,
		})
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{ClientID: "client-123"}
	oldToken := &Token{
		AccessToken:  "old-access",
		RefreshToken: "old-refresh",
		Scopes:       []string{"scope.a", "scope.b"},
	}

	newToken, err := RefreshAccessToken(context.Background(), cfg, oldToken)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if newToken.AccessToken != "new-access" {
		t.Errorf("access_token = %q, want %q", newToken.AccessToken, "new-access")
	}
	// Server did not return refresh_token, so it should be carried over
	if newToken.RefreshToken != "old-refresh" {
		t.Errorf("refresh_token should carry over; got %q, want %q", newToken.RefreshToken, "old-refresh")
	}
	// Server did not return scopes, so they should be carried over
	if len(newToken.Scopes) != 2 || newToken.Scopes[0] != "scope.a" {
		t.Errorf("scopes should carry over; got %v", newToken.Scopes)
	}
	if newToken.Expiry.IsZero() {
		t.Error("Expiry should be set from expires_in")
	}
}

func TestRefreshAccessToken_WithClientSecret_UsesBasicAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok {
			t.Fatal("expected Basic Auth header when ClientSecret is set")
		}
		if user != "cid" {
			t.Errorf("basic auth user = %q, want %q", user, "cid")
		}
		if pass != "csecret" {
			t.Errorf("basic auth pass = %q, want %q", pass, "csecret")
		}

		// client_id must NOT be in the form body when using Basic Auth.
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		if vals.Get("client_id") != "" {
			t.Error("client_id should not be in form body when using Basic Auth")
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token":  "tok",
			"refresh_token": "ref",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{
		ClientID:     "cid",
		ClientSecret: "csecret",
	}
	oldToken := &Token{RefreshToken: "old"}

	_, err := RefreshAccessToken(context.Background(), cfg, oldToken)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRefreshAccessToken_EmptyClientID(t *testing.T) {
	cfg := &config.Config{ClientID: ""}
	oldToken := &Token{RefreshToken: "ref"}

	_, err := RefreshAccessToken(context.Background(), cfg, oldToken)
	if err == nil {
		t.Fatal("expected error when ClientID is empty")
	}
	if !strings.Contains(err.Error(), "MF_CLIENT_ID") {
		t.Errorf("error should mention MF_CLIENT_ID, got: %v", err)
	}
}

type refreshDeadlineTransport struct{ body bool }

func (tr refreshDeadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Body.Close()
	err := fmt.Errorf("private-transport: %w", context.DeadlineExceeded)
	if !tr.body {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(iotest.ErrReader(err))}, nil
}

func TestRefreshAccessToken_HTTPDeadline(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	defer OverrideTokenURL("http://127.0.0.1:1/token?secret=private-query")()
	cfg := &config.Config{ClientID: "test", ClientSecret: "private-secret"}
	for _, phase := range []string{"headers", "body"} {
		t.Run(phase, func(t *testing.T) {
			http.DefaultTransport = refreshDeadlineTransport{body: phase == "body"}
			_, err := RefreshAccessToken(t.Context(), cfg, &Token{RefreshToken: "private-refresh"})
			if t.Context().Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("HTTP deadline lost with live parent: %v", err)
			}
			for ; err != nil; err = errors.Unwrap(err) {
				if strings.Contains(err.Error(), "private-") {
					t.Fatal("refresh deadline exposed a transport error")
				}
			}
		})
	}
}

func TestRefreshAccessToken_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":"invalid_token"}`)
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{ClientID: "cid"}
	oldToken := &Token{RefreshToken: "bad-refresh"}

	_, err := RefreshAccessToken(context.Background(), cfg, oldToken)
	if err == nil {
		t.Fatal("expected error for non-200 response")
	}
	if !strings.Contains(err.Error(), "status 401") {
		t.Errorf("error should contain status 401, got: %v", err)
	}
}

func TestRefreshAccessToken_OAuthErrors(t *testing.T) {
	const failure = "token refresh failed (status 400)"
	for _, tc := range []struct{ code, access, refresh, secret, detail string }{
		{"invalid_grant", "old", "used", "private", "invalid_grant. Run mf auth login"},
		{"invalid_client", "old", "used", "private", "invalid_client"},
		{"invalid_request", "old", "used", "private", "invalid_request"},
		{"unauthorized_client", "old", "used", "private", "unauthorized_client"},
		{"unsupported_grant_type", "old", "used", "private", "unsupported_grant_type"},
		{"invalid_scope", "old", "used", "private", "invalid_scope"},
		{"private-code", "old", "used", "private", ""},
		{"invalid_grant", "invalid_grant", "used", "private", ""},
		{"invalid_grant", "old", "invalid_grant", "private", ""},
		{"invalid_client", "old", "used", "invalid_client", ""},
		{"invalid_grant", "old", "used", "grant", ""},
	} {
		t.Run(tc.code, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprintf(w, `{"error":%q,"error_description":"private-text","error_uri":"private-uri"}`, tc.code)
			}))
			defer srv.Close()
			defer OverrideTokenURL(srv.URL)()
			cfg := &config.Config{ClientID: "cid", ClientSecret: tc.secret}
			_, err := RefreshAccessToken(t.Context(), cfg, &Token{AccessToken: tc.access, RefreshToken: tc.refresh})
			want := failure
			if tc.detail != "" {
				want += ": " + tc.detail
			}
			if err == nil || err.Error() != want {
				t.Errorf("refresh error = %v, want %s", err, want)
			}
		})
	}
}

func TestRefreshAccessToken_PreservesNewRefreshToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"access_token":  "new-access",
			"refresh_token": "rotated-refresh",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer srv.Close()

	origURL := tokenURL
	tokenURL = srv.URL
	defer func() { tokenURL = origURL }()

	cfg := &config.Config{ClientID: "cid"}
	oldToken := &Token{RefreshToken: "old-refresh"}

	newToken, err := RefreshAccessToken(context.Background(), cfg, oldToken)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if newToken.RefreshToken != "rotated-refresh" {
		t.Errorf("refresh_token = %q, want %q", newToken.RefreshToken, "rotated-refresh")
	}
}

// ---------------------------------------------------------------------------
// server.go tests
// ---------------------------------------------------------------------------

// freePort asks the OS for an available port.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("freePort: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func TestStartCallbackServer_Success(t *testing.T) {
	state := "test-state-abc"
	code := "auth-code-xyz"
	port := freePort(t)

	// Use StartCallbackServerAsync to avoid time.Sleep for readiness.
	ch, err := StartCallbackServerAsync(port, state)
	if err != nil {
		t.Fatalf("StartCallbackServerAsync failed: %v", err)
	}

	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s&state=%s", port, code, state)
	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("callback status = %d, want 200", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Authentication Successful") {
		t.Errorf("response body should contain success message, got: %s", body)
	}

	res := <-ch
	if res.Err != nil {
		t.Fatalf("server returned error: %v", res.Err)
	}
	if res.Code != code {
		t.Errorf("returned code = %q, want %q", res.Code, code)
	}
}

func TestStartCallbackServer_StateMismatch(t *testing.T) {
	port := freePort(t)

	ch, err := StartCallbackServerAsync(port, "expected-state")
	if err != nil {
		t.Fatalf("StartCallbackServerAsync failed: %v", err)
	}

	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?code=abc&state=wrong-state", port)
	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", resp.StatusCode)
	}

	res := <-ch
	if res.Err == nil {
		t.Fatal("expected error for state mismatch")
	}
	if !strings.Contains(res.Err.Error(), "state mismatch") {
		t.Errorf("error should mention state mismatch, got: %v", res.Err)
	}
}

func TestStartCallbackServer_MissingCode(t *testing.T) {
	port := freePort(t)

	ch, err := StartCallbackServerAsync(port, "my-state")
	if err != nil {
		t.Fatalf("StartCallbackServerAsync failed: %v", err)
	}

	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?state=my-state", port)
	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", resp.StatusCode)
	}

	res := <-ch
	if res.Err == nil {
		t.Fatal("expected error for missing code")
	}
	if !strings.Contains(res.Err.Error(), "missing code") {
		t.Errorf("error should mention missing code, got: %v", res.Err)
	}
}

func TestStartCallbackServer_AuthorizationError(t *testing.T) {
	port := freePort(t)

	ch, err := StartCallbackServerAsync(port, "my-state")
	if err != nil {
		t.Fatalf("StartCallbackServerAsync failed: %v", err)
	}

	callbackURL := fmt.Sprintf(
		"http://127.0.0.1:%d/callback?state=my-state&error=access_denied&error_description=user+denied",
		port,
	)
	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", resp.StatusCode)
	}

	res := <-ch
	if res.Err == nil {
		t.Fatal("expected error for authorization error param")
	}
	if !strings.Contains(res.Err.Error(), "access_denied") {
		t.Errorf("error should contain error code, got: %v", res.Err)
	}
}

func TestStartCallbackServerAsync_Success(t *testing.T) {
	state := "async-state"
	code := "async-code"
	port := freePort(t)

	ch, err := StartCallbackServerAsync(port, state)
	if err != nil {
		t.Fatalf("StartCallbackServerAsync failed: %v", err)
	}

	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s&state=%s", port, code, state)
	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("callback status = %d, want 200", resp.StatusCode)
	}

	res := <-ch
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if res.Code != code {
		t.Errorf("Code = %q, want %q", res.Code, code)
	}
}

func TestStartCallbackServerAsync_StateMismatch(t *testing.T) {
	port := freePort(t)

	ch, err := StartCallbackServerAsync(port, "correct-state")
	if err != nil {
		t.Fatalf("StartCallbackServerAsync failed: %v", err)
	}

	callbackURL := fmt.Sprintf("http://127.0.0.1:%d/callback?code=abc&state=wrong", port)
	resp, err := http.Get(callbackURL)
	if err != nil {
		t.Fatalf("GET callback failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback status = %d, want 400", resp.StatusCode)
	}

	res := <-ch
	if res.Err == nil {
		t.Fatal("expected error for state mismatch")
	}
	if !strings.Contains(res.Err.Error(), "state mismatch") {
		t.Errorf("error should mention state mismatch, got: %v", res.Err)
	}
}

// ---------------------------------------------------------------------------
// scope helper tests
// ---------------------------------------------------------------------------

func TestAllScopes_IncludesInvoiceReadAndWrite(t *testing.T) {
	want := map[string]bool{
		"mfc/invoice/data.read":  false,
		"mfc/invoice/data.write": false,
	}
	for _, s := range AllScopes {
		if _, ok := want[s]; ok {
			want[s] = true
		}
	}
	for s, found := range want {
		if !found {
			t.Errorf("AllScopes missing %q", s)
		}
	}
}

func TestDefaultScopes_DoesNotIncludeInvoice(t *testing.T) {
	for _, s := range DefaultScopes {
		if strings.HasPrefix(s, "mfc/invoice/") {
			t.Errorf("DefaultScopes unexpectedly contains %q", s)
		}
	}
}

func TestHasScope_NilToken(t *testing.T) {
	if HasScope(nil, "mfc/invoice/data.read") {
		t.Error("HasScope(nil, ...) should be false")
	}
}

func TestHasScope_EmptyTokenScopes(t *testing.T) {
	tok := &Token{}
	if HasScope(tok, "mfc/invoice/data.read") {
		t.Error("HasScope on empty Scopes should be false")
	}
}

func TestHasScope_BlankSearchScope(t *testing.T) {
	tok := &Token{Scopes: []string{"mfc/invoice/data.read"}}
	if HasScope(tok, "   ") {
		t.Error("HasScope with blank scope should be false")
	}
}

func TestHasScope_WhitespacePadded(t *testing.T) {
	tok := &Token{Scopes: []string{"  mfc/invoice/data.read  "}}
	if !HasScope(tok, "mfc/invoice/data.read") {
		t.Error("HasScope should trim whitespace in stored scope")
	}
}

func TestHasScope_CaseSensitive(t *testing.T) {
	tok := &Token{Scopes: []string{"Mfc/Invoice/Data.Read"}}
	if HasScope(tok, "mfc/invoice/data.read") {
		t.Error("HasScope should be case-sensitive")
	}
}

func TestHasScope_Duplicates(t *testing.T) {
	tok := &Token{Scopes: []string{"mfc/invoice/data.read", "mfc/invoice/data.read"}}
	if !HasScope(tok, "mfc/invoice/data.read") {
		t.Error("HasScope should still return true for duplicated entries")
	}
}

func TestHasAnyScope(t *testing.T) {
	tok := &Token{Scopes: []string{"mfc/invoice/data.write"}}
	if !HasAnyScope(tok, "mfc/invoice/data.read", "mfc/invoice/data.write") {
		t.Error("HasAnyScope should match any scope present")
	}
	if HasAnyScope(tok, "mfc/invoice/data.read") {
		t.Error("HasAnyScope must not match when no listed scope is present")
	}
	if HasAnyScope(nil, "x") {
		t.Error("HasAnyScope(nil, ...) should be false")
	}
}

func TestSaveToken_AtomicReplacement(t *testing.T) {
	cfg := &config.Config{ConfigDir: filepath.Join(t.TempDir(), "config")}
	old := &Token{AccessToken: "old"}
	if err := SaveToken(cfg, old); err != nil {
		t.Fatal(err)
	}
	path := TokenPath(cfg)
	if err := os.Link(path, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := SaveToken(cfg, &Token{AccessToken: "new"}); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{cfg.ConfigDir: 0700, path: 0600, path + ".tmp": 0600} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != mode {
			t.Errorf("unexpected permissions or missing file: %s", p)
		}
	}
	data, err := os.ReadFile(path + ".tmp")
	if err != nil || !strings.Contains(string(data), `"old"`) {
		t.Fatal("previous inode overwritten")
	}
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := SaveToken(cfg, old); err == nil {
		t.Fatal("expected rename failure")
	}
	if entries, err := os.ReadDir(cfg.ConfigDir); err != nil || len(entries) != 4 {
		t.Fatal("temporary file leaked or existing file removed")
	}
}

func TestRefreshIfNeeded_FailurePreservesToken(t *testing.T) {
	cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test", ClientSecret: "private-secret"}
	if err := SaveToken(cfg, &Token{AccessToken: "private-access", RefreshToken: "private-refresh", Expiry: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	rejected, err := LoadToken(cfg)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(TokenPath(cfg))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status int
		body   string
	}{
		{200, `{"access_token":"private-\r\n","expires_in":3600}`},
		{200, `{"access_token":"private-\u0000","expires_in":3600}`},
		{200, `{"access_token":"private-\u007f","expires_in":3600}`},
		{200, `{"access_token":"private-new","refresh_token":"private-\t","expires_in":3600}`},
		{200, `{"access_token":"private-new","refresh_token":"   ","expires_in":3600}`},
		{200, `{"access_token":"private-new","refresh_token":"private-rotated","expires_in":10}`},
		{400, "private-access private-refresh private-secret private-body"},
		{200, `{"expiry":"private-body"}`},
		{200, `{"refresh_token":"private-body","expires_in":3600}`},
		{200, `{"access_token":"private-body","expires_in":-1}`},
		{200, `{"access_token":"private-body","expires_in":0}`},
		{200, `{"access_token":"private-body","expires_in":null}`},
		{200, `{"access_token":"private-body","expires_in":"3600"}`},
		{200, `{"access_token":"private-body","expiry":null}`},
		{200, `{"access_token":"private-body","expiry":"0001-01-01T00:00:00Z"}`},
		{200, `{"access_token":"private-body","expires_in":18446747674}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		restore := OverrideTokenURL(srv.URL)
		updated, _, err := RefreshIfNeeded(t.Context(), cfg, rejected)
		restore()
		srv.Close()
		if err == nil || updated != nil {
			t.Errorf("accepted invalid response with status %d", tc.status)
		}
		for ; err != nil; err = errors.Unwrap(err) {
			if strings.Contains(err.Error(), "private-") {
				t.Error("error revealed a credential")
			}
		}
		after, err := os.ReadFile(TokenPath(cfg))
		if err != nil || string(before) != string(after) {
			t.Fatal("saved token changed on failure")
		}
	}
}

func TestGetValidToken_ProcessLock(t *testing.T) {
	const childMode = "mf-test-process-lock"
	const fixture = "expired-process-lock-fixture"
	if flag.Arg(0) == childMode {
		cfg := &config.Config{ConfigDir: "."}
		if token, err := LoadToken(cfg); err != nil || token.AccessToken != fixture || !token.Expiry.IsZero() {
			t.Fatal("missing process lock test fixture")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		_, _, err := GetValidToken(ctx, cfg)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("child bypassed token lock")
		}
		return
	}
	cfg := &config.Config{ConfigDir: t.TempDir()}
	if err := SaveToken(cfg, &Token{AccessToken: fixture}); err != nil {
		t.Fatal(err)
	}
	lock := flock.New(TokenPath(cfg) + ".lock")
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGetValidToken_ProcessLock$", "--", childMode)
	cmd.Dir = cfg.ConfigDir
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0"}
	if err := cmd.Run(); err != nil {
		t.Fatalf("child lock check failed: %v", err)
	}
}

func TestGetValidToken_IgnoresInheritedLockDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")
	const legacy = `{"access_token":"unrelated","expiry":"2099-01-01T00:00:00Z"}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGetValidToken_ProcessLock$")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"MF_TEST_LOCK_DIR=" + dir, "GORACE=atexit_sleep_ms=0"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("process lock test failed: %v: %s", err, out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "token.json" {
		t.Errorf("inherited directory contains %v, want only token.json", entries)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != legacy {
		t.Error("inherited token.json changed")
	}
}

func TestSaveToken_FailureKeepsPreviousContents(t *testing.T) {
	cfg := &config.Config{ConfigDir: t.TempDir()}
	if err := SaveToken(cfg, &Token{AccessToken: "original", Expiry: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := SaveToken(cfg, &Token{AccessToken: "valid", Expiry: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}); err == nil {
		t.Fatal("expected serialization failure")
	}
	saved, err := LoadToken(cfg)
	if err != nil || saved.AccessToken != "original" {
		t.Fatal("previous token lost")
	}
	if entries, err := os.ReadDir(cfg.ConfigDir); err != nil || len(entries) != 2 {
		t.Fatal("temporary file left behind")
	}
}

func TestSaveToken_RejectsInvalidCredentials(t *testing.T) {
	cfg := &config.Config{ConfigDir: t.TempDir()}
	if err := SaveToken(cfg, &Token{AccessToken: "original", Expiry: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"   ", "private-\r", "private-\n", "private-\x00", "private-\x7f", "private-\t"} {
		for _, token := range []*Token{{AccessToken: value}, {AccessToken: "new", RefreshToken: value}} {
			err := SaveToken(cfg, token)
			if err == nil || strings.Contains(err.Error(), "private-") {
				t.Fatal("expected safe rejection")
			}
			saved, err := LoadToken(cfg)
			if err != nil || saved.AccessToken != "original" {
				t.Fatal("invalid credentials replaced saved token")
			}
		}
	}
}

func TestSaveToken_BearerSyntax(t *testing.T) {
	for _, tc := range []struct {
		access string
		valid  bool
	}{
		{"bad,token", false}, {"bad=token", false}, {"=token", false}, {"==", false},
		{"eyJhbGciOiJIUzI1NiJ9.e30.signature", true}, {"Ab09-_~", true}, {"a+/=", true}, {"aA==", true},
	} {
		cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
		original := &Token{AccessToken: "old", RefreshToken: "opaque,=value", Expiry: time.Now().Add(time.Hour)}
		if err := SaveToken(cfg, original); err != nil {
			t.Fatal(err)
		}
		rejected, err := LoadToken(cfg)
		if err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(TokenPath(cfg))
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.FormValue("refresh_token") != original.RefreshToken {
				t.Error("opaque refresh token changed")
			}
			fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"new,=value","expires_in":3600}`, tc.access)
		}))
		restore := OverrideTokenURL(srv.URL)
		_, _, refreshErr := RefreshIfNeeded(t.Context(), cfg, rejected)
		restore()
		srv.Close()
		if (refreshErr == nil) != tc.valid {
			t.Error("unexpected refresh result")
		}
		after, err := os.ReadFile(TokenPath(cfg))
		if err != nil || (!tc.valid && string(before) != string(after)) {
			t.Fatal("refresh damaged saved credentials")
		}
		saveErr := SaveToken(cfg, &Token{AccessToken: tc.access, RefreshToken: "new,=value"})
		if (saveErr == nil) != tc.valid {
			t.Error("unexpected save result")
		}
		after, err = os.ReadFile(TokenPath(cfg))
		if err != nil || (!tc.valid && string(before) != string(after)) {
			t.Fatal("direct save damaged credentials")
		}
	}
}

func TestRemoveToken_AlreadyLoggedOut(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{dir, filepath.Join(dir, "missing")} {
		if err := RemoveToken(t.Context(), &config.Config{ConfigDir: path}); err != nil {
			t.Errorf("logout without a token: %v", err)
		}
	}
}

func TestRefreshIfNeeded_SessionLock(t *testing.T) {
	cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
	legacy := &Token{AccessToken: "old", RefreshToken: "opaque", Expiry: time.Now().Add(time.Hour)}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(TokenPath(cfg), data, 0600); err != nil {
		t.Fatal(err)
	}
	initial, _, err := GetValidToken(t.Context(), cfg)
	if err != nil || initial.SessionID == "" {
		t.Fatal("legacy session not identified")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, change := range []func(context.Context) error{
			func(ctx context.Context) error { return SaveNewSessionToken(ctx, cfg, legacy) },
			func(ctx context.Context) error { return RemoveToken(ctx, cfg) },
		} {
			ctx, cancel := context.WithTimeout(r.Context(), 50*time.Millisecond)
			err := change(ctx)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Error("session change bypassed refresh lock")
			}
		}
		fmt.Fprint(w, `{"access_token":"updated","session_id":"foreign","expires_in":3600}`)
	}))
	defer srv.Close()
	defer OverrideTokenURL(srv.URL)()
	updated, _, err := RefreshIfNeeded(t.Context(), cfg, initial)
	if err != nil || updated.SessionID != initial.SessionID {
		t.Fatal("refresh changed session")
	}
	if err := SaveNewSessionToken(t.Context(), cfg, updated); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadToken(cfg)
	if err != nil || saved.SessionID == updated.SessionID {
		t.Fatal("login reused session")
	}
}

func TestGetValidToken_ReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	for _, tc := range []struct {
		name          string
		lock, expired bool
	}{
		{"no lock", false, false}, {"existing lock", true, false}, {"expired", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{ConfigDir: t.TempDir()}
			path := TokenPath(cfg)
			token := Token{AccessToken: "valid", RefreshToken: "opaque"}
			if !tc.expired {
				token.Expiry = time.Now().Add(time.Hour)
			}
			data, err := json.Marshal(token)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.lock {
				if err := os.WriteFile(path+".lock", nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(cfg.ConfigDir, 0500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(cfg.ConfigDir, 0700); err != nil {
					t.Error(err)
				}
			})
			got, _, err := GetValidToken(t.Context(), cfg)
			if tc.expired {
				if !errors.Is(err, os.ErrPermission) || got != nil {
					t.Error("expected lock permission failure")
				}
			} else {
				if err != nil || got.SessionID != "" || got.Generation != 0 || got.AccessToken != "valid" {
					t.Fatalf("expected unchanged legacy token: %v", err)
				}
				if _, _, err := RefreshIfNeeded(t.Context(), cfg, got); err == nil {
					t.Error("accepted unidentified session")
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(data) {
				t.Error("token changed")
			}
		})
	}
}

func TestRefreshIfNeeded_ReadOnlyExistingLock(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	for _, tc := range []struct {
		name             string
		legacy, rejected bool
	}{
		{"expired", false, false}, {"legacy expired", true, false},
		{"401", false, true}, {"legacy 401", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{ConfigDir: t.TempDir(), ClientID: "test"}
			token := &Token{AccessToken: "old", RefreshToken: "opaque"}
			if tc.rejected {
				token.Expiry = time.Now().Add(time.Hour)
			}
			if err := SaveToken(cfg, token); err != nil {
				t.Fatal(err)
			}
			path := TokenPath(cfg)
			if tc.legacy {
				data, err := json.Marshal(token)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path + ".lock"); err != nil {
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
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				fmt.Fprint(w, `{"access_token":"new","refresh_token":"rotated","expires_in":3600}`)
			}))
			defer srv.Close()
			defer OverrideTokenURL(srv.URL)()
			var rejected *Token
			if tc.rejected {
				rejected, _, err = GetValidToken(t.Context(), cfg)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := RefreshIfNeeded(t.Context(), cfg, rejected); err == nil {
				t.Error("expected refresh failure")
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("refresh calls = %d, want 0", n)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(before) != string(after) {
				t.Error("saved contents changed")
			}
			if entries, err := os.ReadDir(cfg.ConfigDir); err != nil || len(entries) != 2 {
				t.Error("unexpected temporary file")
			}
		})
	}
}
