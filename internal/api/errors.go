package api

import (
	"encoding/json"
	"fmt"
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
			msgs[i] = fmt.Sprintf("[%s] %s", detail.Code, detail.Message)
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

// ParseErrorResponse parses an API error response body into an APIError.
//
// It tries the MoneyForward shape (`{"errors":[{"code":..,"message":..}]}`)
// first and falls back to the OAuth-style shape used by 401/403 token
// errors (`{"error":"insufficient_scope","error_description":"...",
// "error_uri":"..."}`). Anything else is preserved verbatim in
// RawResponse.
func ParseErrorResponse(statusCode int, body []byte) *APIError {
	return parseErrorResponse(statusCode, body, nil)
}

type responseSecrets []string

func (secrets responseSecrets) contains(values ...string) bool {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		for _, value := range values {
			if strings.Contains(value, secret) {
				return true
			}
		}
	}
	return false
}

func parseErrorResponse(statusCode int, body []byte, secrets responseSecrets) *APIError {
	apiErr := &APIError{
		StatusCode: statusCode,
	}

	var errResp model.ErrorResponse
	if err := json.Unmarshal(body, &errResp); err == nil && len(errResp.Errors) > 0 {
		apiErr.Errors = errResp.Errors
		for _, detail := range apiErr.Errors {
			if secrets.contains(detail.Code, detail.Message) {
				return redactedError(apiErr)
			}
		}
		return apiErr
	}

	apiErr.RawResponse = string(body)
	var oauth struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		ErrorURI         string `json:"error_uri"`
	}
	if err := json.Unmarshal(body, &oauth); err != nil || (oauth.Error == "" && oauth.ErrorDescription == "") {
		if secrets.contains(apiErr.RawResponse) {
			return redactedError(apiErr)
		}
		return apiErr
	}
	apiErr.Errors = []model.ErrorDetail{{Code: oauth.Error}}
	if secrets.contains(apiErr.RawResponse, oauth.Error, oauth.ErrorDescription, oauth.ErrorURI) {
		return redactedError(apiErr)
	}
	// The CLI also checks raw responses for scope codes. Never infer one from prose.
	if secrets != nil && oauth.Error != "insufficient_scope" && oauth.Error != "invalid_scope" &&
		(strings.Contains(apiErr.RawResponse, "insufficient_scope") || strings.Contains(apiErr.RawResponse, "invalid_scope")) {
		return redactedError(apiErr)
	}
	msg := oauth.ErrorDescription
	if oauth.ErrorURI != "" {
		if msg != "" {
			msg = fmt.Sprintf("%s (see %s)", msg, oauth.ErrorURI)
		} else {
			msg = fmt.Sprintf("see %s", oauth.ErrorURI)
		}
	}
	apiErr.Errors[0].Message = msg
	return apiErr
}

func redactedError(apiErr *APIError) *APIError {
	safe := &APIError{StatusCode: apiErr.StatusCode}
	for _, detail := range apiErr.Errors {
		switch detail.Code {
		case "insufficient_scope", "invalid_scope":
			safe.Errors = []model.ErrorDetail{{Code: detail.Code}}
			return safe
		}
	}
	return safe
}
