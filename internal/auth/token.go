package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/beatinaniwa/mf-cli/internal/config"
	"github.com/gofrs/flock"
)

// Token represents an OAuth 2.0 token.
type Token struct {
	SessionID    string    `json:"session_id,omitempty"`
	Generation   uint64    `json:"generation,omitempty"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	ExpiresIn    int       `json:"expires_in,omitempty"`
	Expiry       time.Time `json:"expiry"`
	Scopes       []string  `json:"scopes"`
}

// SetExpiryFromExpiresIn computes the Expiry field from ExpiresIn (seconds).
func (t *Token) SetExpiryFromExpiresIn() {
	if t.ExpiresIn > 0 && t.Expiry.IsZero() {
		t.Expiry = time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)
	}
}

const expiryBuffer = 30 * time.Second

// TokenPath returns the file path for the persisted token.
func TokenPath(cfg *config.Config) string {
	return filepath.Join(cfg.ConfigDir, "token.json")
}

func lockToken(ctx context.Context, cfg *config.Config) (*flock.Flock, error) {
	fl := flock.New(TokenPath(cfg) + ".lock")
	locked, err := fl.TryLockContext(ctx, 20*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("acquiring token lock: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("token lock unavailable")
	}
	return fl, nil
}

// SaveToken starts a new session even when the provider repeats a token.
func SaveToken(cfg *config.Config, token *Token) error {
	return SaveNewSessionToken(context.Background(), cfg, token)
}

func SaveNewSessionToken(ctx context.Context, cfg *config.Config, token *Token) error {
	if !token.validCredentials() {
		return fmt.Errorf("invalid token credentials")
	}
	if err := os.MkdirAll(cfg.ConfigDir, 0700); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}
	fl, err := lockToken(ctx, cfg)
	if err != nil {
		return err
	}
	defer fl.Unlock()
	session := *token
	session.SessionID = rand.Text()
	session.Generation = 1
	tmp, err := createTokenTemp(cfg)
	if err != nil {
		return err
	}
	return saveTokenLocked(cfg, &session, tmp)
}

func RemoveToken(ctx context.Context, cfg *config.Config) error {
	fl, err := lockToken(ctx, cfg)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(TokenPath(cfg)); errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	defer fl.Unlock()
	err = os.Remove(TokenPath(cfg))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func createTokenTemp(cfg *config.Config) (*os.File, error) {
	if err := os.MkdirAll(cfg.ConfigDir, 0700); err != nil {
		return nil, fmt.Errorf("creating config dir: %w", err)
	}
	tmp, err := os.CreateTemp(cfg.ConfigDir, "token.json.tmp-*")
	if err != nil {
		return nil, fmt.Errorf("creating temporary token file: %w", err)
	}
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		os.Remove(tmp.Name())
		return nil, fmt.Errorf("setting token permissions: %w", err)
	}
	return tmp, nil
}

// saveTokenLocked takes ownership of the reserved file.
func saveTokenLocked(cfg *config.Config, token *Token, tmp *os.File) error {
	defer os.Remove(tmp.Name())
	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		_ = tmp.Close()
		return fmt.Errorf("marshaling token: %w", err)
	}
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil {
		return fmt.Errorf("writing temporary token file: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("closing temporary token file: %w", closeErr)
	}
	if err := os.Rename(tmp.Name(), TokenPath(cfg)); err != nil {
		return fmt.Errorf("renaming token file: %w", err)
	}
	return nil
}

// LoadToken reads a token from disk.
func LoadToken(cfg *config.Config) (*Token, error) {
	data, err := os.ReadFile(TokenPath(cfg))
	if err != nil {
		return nil, fmt.Errorf("reading token file: %w", err)
	}

	var token Token
	if err := json.Unmarshal(data, &token); err != nil {
		return nil, fmt.Errorf("invalid token file")
	}
	return &token, nil
}

// IsExpired reports whether the token has expired (with a 30-second buffer).
func (t *Token) IsExpired() bool {
	return t.Expiry.Before(time.Now().Add(expiryBuffer))
}

// RFC 6750 section 2.1 permits padding only at the end of a b64token.
var bearerToken = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func validRefreshToken(value string) bool {
	for _, r := range value {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return value != ""
}

func (t *Token) validCredentials() bool {
	return t != nil && bearerToken.MatchString(t.AccessToken) && (t.RefreshToken == "" || validRefreshToken(t.RefreshToken))
}

func (t *Token) valid() bool { return t.validCredentials() && !t.IsExpired() }

const maxRefreshErrorSize = 64 << 10

func refreshError(status int, body []byte, secrets ...string) error {
	failure := fmt.Errorf("token refresh failed (status %d)", status)
	var response struct {
		Code string `json:"error"`
	}
	if len(body) > maxRefreshErrorSize || json.Unmarshal(body, &response) != nil {
		return failure
	}
	detail := response.Code
	switch detail {
	case "invalid_grant":
		detail += ". Run mf auth login"
	case "invalid_request", "invalid_client", "unauthorized_client", "unsupported_grant_type", "invalid_scope":
	default:
		return failure
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(detail, secret) {
			return failure
		}
	}
	return fmt.Errorf("%w: %s", failure, detail)
}

// RefreshAccessToken exchanges a refresh token for a new access token.
func RefreshAccessToken(ctx context.Context, cfg *config.Config, token *Token) (*Token, error) {
	updated, _, err := refreshAccessToken(ctx, cfg, token)
	return updated, err
}

type refreshResponse struct {
	Token
	ExpiresIn json.RawMessage `json:"expires_in"`
	Expiry    json.RawMessage `json:"expiry"`
}

func refreshAccessToken(ctx context.Context, cfg *config.Config, token *Token) (*Token, []string, error) {
	body, err := requestRefresh(ctx, cfg, token)
	if err != nil {
		return nil, nil, err
	}
	var response refreshResponse
	err = json.Unmarshal(body, &response)
	// A type error in another field can leave both credentials decoded.
	secrets := []string{response.AccessToken, response.RefreshToken}
	if err != nil {
		return nil, secrets, fmt.Errorf("invalid refresh response")
	}
	updated, err := response.validatedToken(token)
	return updated, secrets, err
}

func requestRefresh(ctx context.Context, cfg *config.Config, token *Token) ([]byte, error) {
	if err := cfg.RequireClientID(); err != nil {
		return nil, fmt.Errorf("cannot refresh token: %w", err)
	}
	if !validRefreshToken(token.RefreshToken) {
		return nil, fmt.Errorf("invalid refresh token")
	}
	data := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {token.RefreshToken},
	}
	if cfg.ClientSecret == "" {
		data.Set("client_id", cfg.ClientID)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("creating refresh request failed")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cfg.ClientSecret != "" {
		req.SetBasicAuth(cfg.ClientID, cfg.ClientSecret)
	}

	httpClient := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, fmt.Errorf("token refresh request failed")
	}
	defer resp.Body.Close()

	var reader io.Reader = resp.Body
	if resp.StatusCode != http.StatusOK {
		reader = io.LimitReader(reader, maxRefreshErrorSize+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, fmt.Errorf("reading refresh response failed")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, refreshError(resp.StatusCode, body, token.AccessToken, token.RefreshToken, cfg.ClientSecret)
	}
	return body, nil
}

func (response *refreshResponse) validatedToken(token *Token) (*Token, error) {
	newToken := response.Token
	if response.ExpiresIn != nil {
		if err := json.Unmarshal(response.ExpiresIn, &newToken.ExpiresIn); err != nil ||
			newToken.ExpiresIn <= 0 || int64(newToken.ExpiresIn) > math.MaxInt64/int64(time.Second) {
			return nil, fmt.Errorf("invalid refresh lifetime")
		}
	}
	if response.Expiry != nil {
		if err := json.Unmarshal(response.Expiry, &newToken.Expiry); err != nil || newToken.Expiry.IsZero() {
			return nil, fmt.Errorf("invalid refresh expiry")
		}
	}
	if response.ExpiresIn == nil && response.Expiry == nil {
		// Money Forward documents a one-hour access token lifetime.
		newToken.ExpiresIn = 3600
	}
	newToken.SetExpiryFromExpiresIn()
	if newToken.RefreshToken == "" {
		newToken.RefreshToken = token.RefreshToken
	}
	if !newToken.valid() {
		return nil, fmt.Errorf("invalid or expired token response")
	}
	if len(newToken.Scopes) == 0 {
		newToken.Scopes = token.Scopes
	}
	return &newToken, nil
}

func GetValidToken(ctx context.Context, cfg *config.Config) (*Token, []string, error) {
	return RefreshIfNeeded(ctx, cfg, nil)
}

var ErrSessionChanged = errors.New("login session changed")

// Replay serializes dispatch with login and logout until response headers arrive.
func Replay(ctx context.Context, cfg *config.Config, sessionID string, send func(*Token) (*http.Response, error)) (*http.Response, error) {
	fl, err := lockToken(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer fl.Unlock()
	current, err := LoadToken(cfg)
	if err != nil || sessionID == "" || current.SessionID != sessionID || !current.valid() {
		return nil, ErrSessionChanged
	}
	return send(current)
}

func isReadOnlyError(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// RefreshIfNeeded returns a usable token only on success. Its second result
// is for redaction even when validation or persistence fails.
// A rejected request may only be replayed within its original login.
func RefreshIfNeeded(ctx context.Context, cfg *config.Config, rejected *Token) (*Token, []string, error) {
	fl, err := lockToken(ctx, cfg)
	if err != nil {
		if rejected == nil && isReadOnlyError(err) {
			if stored, loadErr := LoadToken(cfg); loadErr == nil && stored.valid() {
				return stored, nil, nil
			}
		}
		return nil, nil, err
	}
	defer fl.Unlock()
	token, err := LoadToken(cfg)
	if err != nil {
		return nil, nil, err
	}
	if rejected != nil && (token.SessionID == "" || token.SessionID != rejected.SessionID) {
		return nil, nil, ErrSessionChanged
	}
	var previous []string
	unchanged := rejected != nil && token.Generation <= rejected.Generation &&
		token.AccessToken == rejected.AccessToken && token.RefreshToken == rejected.RefreshToken &&
		token.Expiry.Equal(rejected.Expiry)
	needsRefresh := !token.valid() || unchanged
	if !needsRefresh && token.SessionID != "" && token.Generation != 0 {
		return token, nil, nil
	}
	// A refresh may invalidate the old credentials. Reserve the replacement first.
	tmp, err := createTokenTemp(cfg)
	if err != nil {
		if rejected == nil && !needsRefresh && isReadOnlyError(err) && token.valid() {
			return token, nil, nil
		}
		return nil, nil, err
	}
	if needsRefresh {
		previous = []string{token.AccessToken, token.RefreshToken}
		updated, received, err := refreshAccessToken(ctx, cfg, token)
		if err != nil {
			_ = tmp.Close()
			os.Remove(tmp.Name())
			return nil, append(previous, received...), err
		}
		updated.SessionID = token.SessionID
		updated.Generation = token.Generation + 1
		token = updated
	}
	candidate := *token
	if candidate.SessionID == "" {
		candidate.SessionID = rand.Text()
	}
	if candidate.Generation == 0 {
		candidate.Generation = 1
	}
	if err := saveTokenLocked(cfg, &candidate, tmp); err != nil {
		if rejected == nil && !needsRefresh && isReadOnlyError(err) && token.valid() {
			return token, nil, nil
		}
		redact := append(previous, candidate.AccessToken, candidate.RefreshToken)
		return nil, redact, fmt.Errorf("saving token: %w", err)
	}
	return &candidate, previous, nil
}
