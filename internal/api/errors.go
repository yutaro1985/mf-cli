package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/beatinaniwa/mf-cli/internal/model"
)

// APIError represents an error response from the MoneyForward API.
type APIError struct {
	StatusCode  int
	Operation   string
	Errors      []model.ErrorDetail
	RawResponse string
}

func (e *APIError) Error() string {
	if len(e.Errors) > 0 {
		msgs := make([]string, len(e.Errors))
		for i, detail := range e.Errors {
			msgs[i] = "[" + detail.Code + "]"
			if detail.Message != "" {
				msgs[i] += " " + detail.Message
			}
		}
		prefix := fmt.Sprintf("API error %d", e.StatusCode)
		if e.Operation != "" {
			prefix = fmt.Sprintf("API error %d (%s)", e.StatusCode, e.Operation)
		}
		return fmt.Sprintf("%s: %s", prefix, strings.Join(msgs, "; "))
	}
	if e.RawResponse != "" {
		return fmt.Sprintf("API error %d: %s", e.StatusCode, e.RawResponse)
	}
	return fmt.Sprintf("API error %d", e.StatusCode)
}

// ParseErrorResponse returns only documented error codes, never server text.
func ParseErrorResponse(statusCode int, body []byte) *APIError {
	return parseErrorResponse(statusCode, body, nil)
}

type responseSecrets []string

func (secrets responseSecrets) withEncodings(clientID, clientSecret string) responseSecrets {
	// Unpadded variants are also substrings of the padded encodings.
	addBase64 := func(value string) {
		data := []byte(value)
		secrets = append(secrets, base64.RawStdEncoding.EncodeToString(data), base64.RawURLEncoding.EncodeToString(data))
	}
	secrets = append(secrets, clientSecret)
	for _, secret := range secrets {
		if secret != "" {
			addBase64(secret)
			addBase64("Bearer " + secret)
		}
	}
	if clientSecret != "" {
		credentials := clientID + ":" + clientSecret
		addBase64(credentials)
		addBase64("Basic " + base64.StdEncoding.EncodeToString([]byte(credentials)))
	}
	return secrets
}

func (secrets responseSecrets) rateLimitOperation(retryAfter string) string {
	const limited = "rate limited (429)"
	var value, unit string
	if seconds, err := strconv.ParseUint(retryAfter, 10, 64); err == nil {
		value, unit = strconv.FormatUint(seconds, 10), " seconds"
	} else if date, err := http.ParseTime(retryAfter); err == nil {
		value = date.UTC().Format(http.TimeFormat)
	} else {
		return limited
	}
	if secrets.contains(retryAfter) || secrets.contains(value) {
		return limited
	}
	return limited + ", retry after " + value + unit
}

func isMarkup(contentType string) bool {
	media, _, _ := strings.Cut(contentType, ";")
	switch strings.ToLower(strings.TrimSpace(media)) {
	case "text/html", "application/xhtml+xml", "text/xml", "application/xml":
		return true
	}
	return false
}

func (secrets responseSecrets) contains(value string) bool {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(value, secret) {
			return true
		}
	}
	return false
}

// Match the code enums in mf_openapi.yaml and the OAuth scope signals used by the invoice CLI.
func knownErrorCode(status int, code string) bool {
	switch code {
	case "insufficient_scope", "invalid_scope":
		return true
	case "no_authentication_information", "access_token_is_not_active_or_invalid":
		return status == http.StatusUnauthorized
	case "invalid_http_verb", "invalid_resource_name", "invalid_uri", "missing_required_header",
		"unsupported_header", "invalid_input", "invalid_query_parameter_value",
		"missing_required_query_parameter", "unsupported_query_parameter", "redundant_query_parameter",
		"invalid_request_body_value", "missing_required_request_body_key", "invalid_request_path_parameter",
		"invalid_query_parameter_combination":
		return status == http.StatusBadRequest
	case "account_is_disabled", "office_is_disabled", "insufficient_permissions":
		return status == http.StatusForbidden
	case "no_accounting_period_found", "no_office_found":
		return status == http.StatusConflict
	case "too_many_requests":
		return status == http.StatusTooManyRequests
	case "operation_timed_out":
		return status == http.StatusInternalServerError
	case "invalid_request_body_parameter", "internal_error":
		return status == http.StatusBadRequest || status == http.StatusNotFound ||
			(status == http.StatusInternalServerError && code == "internal_error")
	case "resource_not_found", "resource_already_exists", "server_busy", "request_body_too_large",
		"request_url_too_long", "unsupported_http_verb":
		return status != http.StatusUnauthorized
	}
	return false
}

func parseErrorResponse(status int, body []byte, secrets responseSecrets) *APIError {
	apiErr := &APIError{StatusCode: status}
	var response struct {
		Errors []struct {
			Code string `json:"code"`
		} `json:"errors"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(body, []byte("\ufeff")), &response); err != nil {
		return apiErr
	}
	addCode := func(code string) {
		if knownErrorCode(status, code) && !secrets.contains(code) {
			apiErr.Errors = append(apiErr.Errors, model.ErrorDetail{Code: code})
		}
	}
	if len(response.Errors) == 0 {
		addCode(response.Error)
	}
	for _, detail := range response.Errors {
		addCode(detail.Code)
		if status == http.StatusUnauthorized && len(apiErr.Errors) > 0 {
			break
		}
	}
	return apiErr
}
