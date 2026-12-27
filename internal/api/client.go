package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/beatinaniwa/mf-cli/internal/auth"
	"github.com/beatinaniwa/mf-cli/internal/config"
)

const (
	maxRetries    = 3
	initialDelay  = 1 * time.Second
	backoffFactor = 2
)

// Client is an HTTP client for the MoneyForward Accounting API.
type Client struct {
	httpClient *http.Client
	baseURL    string
	cfg        *config.Config
	debug      bool
}

// DryRunOutput represents the details of a request without executing it.
type DryRunOutput struct {
	Method string          `json:"method"`
	URL    string          `json:"url"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// NewClient creates a new API client for the MoneyForward Accounting API.
func NewClient(cfg *config.Config, debug bool) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		baseURL:    cfg.BaseURL,
		cfg:        cfg,
		debug:      debug,
	}
}

// NewInvoiceClient creates a new API client for the MoneyForward Invoice API.
//
// The base URL is derived from cfg.InvoiceBaseURL after passing through
// config.NormalizeInvoiceBaseURL: a strict origin-only validation that
// trims trailing slashes / "/api/v3" suffixes and rejects malformed
// values. An empty cfg.InvoiceBaseURL falls back to the production
// default (config.DefaultInvoiceBaseURL); any other invalid value is
// returned as a hard error rather than silently rewritten, so a typo in
// a test fixture cannot accidentally route requests to production.
//
// Resource methods on the returned *Client must build their request
// path including the "/api/v3" prefix (the spec uses servers.url for
// the prefix; CLI HTTP paths concatenate it explicitly to mirror the
// accounting client style).
func NewInvoiceClient(cfg *config.Config, debug bool) (*Client, error) {
	normalized, err := config.NormalizeInvoiceBaseURL(cfg.InvoiceBaseURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		baseURL:    normalized,
		cfg:        cfg,
		debug:      debug,
	}, nil
}

// Do executes an HTTP request against the API with authentication, retry, and error handling.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body any) ([]byte, error) {
	token, previous, err := auth.GetValidToken(ctx, c.cfg)
	if err != nil {
		return nil, fmt.Errorf("getting valid token: %w", err)
	}

	secrets := responseSecrets{token.AccessToken, token.RefreshToken}
	secrets = append(secrets, previous...)
	delay := initialDelay
	refreshed := false
	for attempt := 0; ; attempt++ {
		req, err := c.buildRequest(ctx, method, path, query, body)
		if err != nil {
			return nil, err
		}
		var resp *http.Response
		send := func(current *auth.Token) {
			if current.AccessToken != token.AccessToken || current.RefreshToken != token.RefreshToken {
				secrets = append(secrets, current.AccessToken, current.RefreshToken)
			}
			req.Header.Set("Authorization", "Bearer "+current.AccessToken)
			if c.debug {
				c.logRequest(req)
			}
			resp, err = c.httpClient.Do(req)
		}
		if refreshed {
			if lockErr := auth.WithReplayToken(ctx, c.cfg, token.SessionID, send); lockErr != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, &APIError{StatusCode: http.StatusUnauthorized}
			}
		} else {
			send(token)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, context.DeadlineExceeded
			}
			return nil, fmt.Errorf("executing request failed")
		}
		respBody, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, context.DeadlineExceeded
			}
			return nil, fmt.Errorf("reading response body failed")
		}
		status := resp.StatusCode
		if status < 400 {
			if c.debug {
				c.logResponse(resp)
			}
			return respBody, nil
		}
		if status == http.StatusUnauthorized && !refreshed {
			token, previous, err = auth.RefreshIfNeeded(ctx, c.cfg, token)
			if err == nil {
				secrets = append(secrets, previous...)
				secrets = append(secrets, token.AccessToken, token.RefreshToken)
				refreshed = true
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		rateLimited := status == http.StatusTooManyRequests
		retryAfter := resp.Header.Get("Retry-After")
		if !refreshed && method == http.MethodGet && attempt < maxRetries && (rateLimited || status >= 500) {
			if seconds, err := strconv.Atoi(retryAfter); rateLimited && err == nil {
				delay = time.Duration(seconds) * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			if c.debug {
				fmt.Fprintf(debugWriter(), "[DEBUG] Retry %d/%d\n", attempt+1, maxRetries)
			}
			delay *= backoffFactor
			continue
		}
		if isMarkup(resp.Header.Get("Content-Type")) {
			respBody = nil
		}
		secrets = secrets.withEncodings(c.cfg.ClientID, c.cfg.ClientSecret)
		if status == http.StatusUnauthorized {
			return nil, secrets.redactedError(ParseErrorResponse(status, respBody))
		}
		apiErr := parseErrorResponse(status, respBody, secrets)
		if rateLimited && method != http.MethodGet {
			apiErr.Operation = secrets.rateLimitOperation(retryAfter)
		}
		return nil, apiErr
	}
}

func (c *Client) requestURL(path string, query url.Values) (*url.URL, error) {
	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return nil, fmt.Errorf("parsing URL failed")
	}
	if query == nil {
		return u, nil
	}

	values := make(url.Values, len(query))
	for key, items := range query {
		if (path == "/api/v3/journals" && (key == "account_id" || key == "transaction_ids")) ||
			(path == "/api/v3/sub_accounts" && key == "account_id") {
			for _, id := range items {
				// Accounting IDs arrive escaped. PathUnescape preserves literal '+'.
				raw, err := url.PathUnescape(id)
				if err != nil {
					return nil, fmt.Errorf("invalid URL escape in %s", key)
				}
				values.Add(key, raw)
			}
		} else {
			values[key] = items
		}
	}
	u.RawQuery = values.Encode()
	return u, nil
}

// buildRequest creates an HTTP request with the given parameters.
func (c *Client) buildRequest(ctx context.Context, method, path string, query url.Values, body any) (*http.Request, error) {
	u, err := c.requestURL(path, query)
	if err != nil {
		return nil, err
	}

	var bodyReader io.Reader
	if body != nil {
		jsonBytes, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshaling request body failed")
		}
		bodyReader = bytes.NewBuffer(jsonBytes)
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return nil, fmt.Errorf("creating request failed")
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	return req, nil
}

// logRequest logs request details to stderr, redacting the Authorization header.
func (c *Client) logRequest(req *http.Request) {
	w := debugWriter()
	fmt.Fprintf(w, "[DEBUG] %s %s\n", req.Method, req.URL.Host)
	for key, values := range req.Header {
		for _, v := range values {
			if strings.EqualFold(key, "Authorization") {
				v = "Bearer [REDACTED]"
			}
			fmt.Fprintf(w, "[DEBUG]   %s: %s\n", key, v)
		}
	}
}

// logResponse logs response status to stderr.
func (c *Client) logResponse(resp *http.Response) {
	fmt.Fprintf(debugWriter(), "[DEBUG] Response: %d\n", resp.StatusCode)
}

// Get is a convenience method for GET requests.
func (c *Client) Get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	return c.Do(ctx, http.MethodGet, path, query, nil)
}

// Post is a convenience method for POST requests.
func (c *Client) Post(ctx context.Context, path string, body any) ([]byte, error) {
	return c.Do(ctx, http.MethodPost, path, nil, body)
}

// Put is a convenience method for PUT requests.
func (c *Client) Put(ctx context.Context, path string, body any) ([]byte, error) {
	return c.Do(ctx, http.MethodPut, path, nil, body)
}

// Delete is a convenience method for DELETE requests.
func (c *Client) Delete(ctx context.Context, path string, body any) ([]byte, error) {
	return c.Do(ctx, http.MethodDelete, path, nil, body)
}

// BuildRequest constructs a DryRunOutput without making any network calls.
// For bodies containing "file_data" fields, base64 values are truncated.
func (c *Client) BuildRequest(method, path string, query url.Values, body any) (*DryRunOutput, error) {
	u, err := c.requestURL(path, query)
	if err != nil {
		return nil, err
	}

	out := &DryRunOutput{
		Method: method,
		URL:    u.String(),
	}

	if body != nil {
		jsonBytes, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshaling request body failed")
		}
		jsonBytes = truncateFileData(jsonBytes)
		out.Body = json.RawMessage(jsonBytes)
	}

	return out, nil
}

func truncateFileData(data []byte) []byte {
	if !bytes.Contains(data, []byte(`"file_data"`)) {
		return data
	}
	var parsed any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return data
	}
	truncated := truncateFileDataRecursive(parsed)
	result, err := json.Marshal(truncated)
	if err != nil {
		return data
	}
	return result
}

func truncateFileDataRecursive(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for key, value := range val {
			if key == "file_data" {
				if s, ok := value.(string); ok && len(s) > 64 {
					val[key] = s[:64] + "...(truncated)"
				}
			} else {
				val[key] = truncateFileDataRecursive(value)
			}
		}
		return val
	case []any:
		for i, item := range val {
			val[i] = truncateFileDataRecursive(item)
		}
		return val
	default:
		return v
	}
}
