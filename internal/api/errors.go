package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
// "error_uri":"..."}`). Other non-markup bodies are preserved in
// RawResponse.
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
	if containsSecret(retryAfter, secrets) || containsSecret(value, secrets) {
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

var (
	markup        = regexp.MustCompile(`(?s)<!--.*?-->|</?[a-zA-Z!][a-zA-Z0-9:-]*(?:\s[^>]*)?/?>`)
	percentEscape = regexp.MustCompile(`%[[:xdigit:]]{2}`)
	jsonEscape    = regexp.MustCompile(`(?:\\(?:u[[:xdigit:]]{4}|["\\/bfnrt]))+`)
)

func permissivePercentDecode(in string) string {
	return percentEscape.ReplaceAllStringFunc(in, func(match string) string {
		n, _ := strconv.ParseUint(match[1:], 16, 8)
		return string([]byte{byte(n)})
	})
}

func decodeJSONEscapes(in string) string {
	return jsonEscape.ReplaceAllStringFunc(in, func(match string) string {
		var decoded string
		if err := json.Unmarshal([]byte(`"`+match+`"`), &decoded); err != nil {
			return match
		}
		return decoded
	})
}

// Share the work limit across all fields, including failed and duplicate decodes.
type secretScan struct {
	secrets  responseSecrets
	attempts int
	bytes    int
}

const (
	maxBase64Attempts = 1024
	maxScanBytes      = 256 << 10
)

func (scan *secretScan) contains(values ...string) bool {
	for _, value := range values {
		if scan.containsValue(value) {
			return true
		}
	}
	return false
}

func base64Separator(r rune) bool {
	if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
		return false
	}
	return !strings.ContainsRune("+/-_\r\n", r)
}

func (scan *secretScan) addBase64Candidates(text string, minLen int, add func(string) bool) bool {
	decode := func(part string) bool {
		if len(part) < minLen {
			return true
		}
		if scan.attempts >= maxBase64Attempts || len(part) > maxScanBytes-scan.bytes {
			return false
		}
		scan.attempts++
		scan.bytes += len(part)
		encoding := base64.RawStdEncoding
		if strings.ContainsAny(part, "-_") {
			encoding = base64.RawURLEncoding
		}
		decoded, err := encoding.DecodeString(part)
		if err != nil {
			return true
		}
		// Ordinary words can decode to arbitrary bytes. Do not expand binary noise.
		if !utf8.Valid(decoded) {
			for _, secret := range scan.secrets {
				if len(secret) >= 4 && bytes.Contains(decoded, []byte(secret)) {
					return false
				}
			}
			return true
		}
		return add(string(decoded))
	}
	for part := range strings.FieldsFuncSeq(text, base64Separator) {
		// A slash can delimit a path or be part of the encoded data.
		for line := range strings.FieldsSeq(part) {
			for line != "" {
				if !decode(line) {
					return false
				}
				segment, rest, found := strings.Cut(line, "/")
				if found && !decode(segment) {
					return false
				}
				line = rest
			}
		}
		// DecodeString ignores CR and LF. A folded value may follow a line of prose.
		part = strings.Trim(part, "\r\n")
		for {
			i := strings.IndexAny(part, "\r\n")
			if i < 0 {
				break
			}
			if !decode(part) {
				return false
			}
			part = strings.TrimLeft(part[i+1:], "\r\n")
		}
	}
	return true
}

func containsSecret(s string, secrets []string) bool {
	scan := secretScan{secrets: secrets}
	return scan.containsValue(s)
}

func (scan *secretScan) containsValue(s string) bool {
	const maxDepth, maxCandidates = 5, 256
	secrets := scan.secrets
	if len(secrets) == 0 {
		return false
	}
	minBase64Len := 4
	for _, secret := range secrets {
		if secret != "" {
			minBase64Len = min(minBase64Len, base64.RawStdEncoding.EncodedLen(len(secret)))
		}
	}
	type variant struct {
		value     string
		compacted bool
	}
	type candidate struct {
		variant
		depth int
	}
	start := variant{value: s}
	queue := []candidate{{start, 0}}
	seen := map[variant]bool{start: true}
	for i := 0; i < len(queue); i++ {
		cur := queue[i]
		if len(cur.value) > maxScanBytes-scan.bytes {
			return true
		}
		scan.bytes += len(cur.value)
		visible := strings.Map(func(r rune) rune {
			switch r {
			case '\u115f', '\u1160', '\u2800', '\u3164', '\uffa0': // Hangul fillers and braille blank
				return -1
			}
			if unicode.In(r, unicode.Cf, unicode.Mn, unicode.Me) || (unicode.IsControl(r) && !unicode.IsSpace(r)) {
				return -1
			}
			return r
		}, cur.value)
		for _, secret := range secrets {
			if secret != "" && (!cur.compacted || len(secret) >= 4) && strings.Contains(cur.value, secret) {
				return true
			}
		}
		// Stop only if a distinct expansion would exceed the search budget.
		enqueue := func(value variant) bool {
			if seen[value] {
				return true
			}
			if cur.depth >= maxDepth || len(queue) >= maxCandidates {
				return false
			}
			seen[value] = true
			queue = append(queue, candidate{value, cur.depth + 1})
			return true
		}
		v := cur.value
		// Keep short tokens out of matches formed by joining unrelated words.
		if words := strings.Fields(visible); len(words) > 1 && !enqueue(variant{strings.Join(words, ""), true}) {
			return true
		}
		add := func(value string) bool {
			return enqueue(variant{value, cur.compacted})
		}
		// Removing visible non-ASCII text can join unrelated short words.
		ascii := strings.Map(func(r rune) rune {
			if (r >= ' ' && r <= '~') || r == '\t' || r == '\n' || r == '\r' {
				return r
			}
			return -1
		}, visible)
		if !add(visible) || (ascii != visible && !enqueue(variant{ascii, true})) {
			return true
		}
		if strings.Contains(v, "<") && !add(markup.ReplaceAllString(v, "")) {
			return true
		}
		if strings.Contains(v, "&") && !add(html.UnescapeString(v)) {
			return true
		}
		if strings.Contains(v, "%") {
			// Preserve path boundaries before %2F becomes a Base64 digit.
			for segment := range strings.SplitSeq(v, "/") {
				if strings.Contains(segment, "%") && !add(permissivePercentDecode(segment)) {
					return true
				}
			}
			if strings.Contains(v, "/") && !add(permissivePercentDecode(v)) {
				return true
			}
		}
		if strings.Contains(v, "+") && !add(permissivePercentDecode(strings.ReplaceAll(v, "+", " "))) {
			return true
		}
		if strings.Contains(v, `\`) && !add(decodeJSONEscapes(v)) {
			return true
		}
		if !scan.addBase64Candidates(v, minBase64Len, add) {
			return true
		}
		v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "\ufeff"))
		if v == "" || !strings.ContainsAny(v[:1], `[{"`) || !json.Valid([]byte(v)) {
			continue
		}
		// Token visits keys as well as values, including duplicate keys.
		decoder := json.NewDecoder(strings.NewReader(v))
		decoder.UseNumber()
		for {
			item, err := decoder.Token()
			if err != nil {
				break
			}
			if text, ok := item.(string); ok && !add(text) {
				return true
			}
		}
	}
	return false
}

func parseErrorResponse(statusCode int, body []byte, secrets responseSecrets) *APIError {
	scan := secretScan{secrets: secrets}
	body = bytes.TrimPrefix(body, []byte("\ufeff"))
	apiErr := &APIError{
		StatusCode: statusCode,
	}

	var errResp model.ErrorResponse
	if err := json.Unmarshal(body, &errResp); err == nil && len(errResp.Errors) > 0 {
		apiErr.Errors = errResp.Errors
		for _, detail := range apiErr.Errors {
			if scan.contains(detail.Code, detail.Message) {
				return secrets.redactedError(apiErr)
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
		if markup.Match(body) || scan.contains(apiErr.RawResponse) {
			return secrets.redactedError(apiErr)
		}
		return apiErr
	}
	apiErr.Errors = []model.ErrorDetail{{Code: oauth.Error}}
	if scan.contains(apiErr.RawResponse, oauth.Error, oauth.ErrorDescription, oauth.ErrorURI) {
		return secrets.redactedError(apiErr)
	}
	// The CLI also checks raw responses for scope codes. Never infer one from prose.
	if secrets != nil && oauth.Error != "insufficient_scope" && oauth.Error != "invalid_scope" &&
		(strings.Contains(apiErr.RawResponse, "insufficient_scope") || strings.Contains(apiErr.RawResponse, "invalid_scope")) {
		return secrets.redactedError(apiErr)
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

func (secrets responseSecrets) redactedError(apiErr *APIError) *APIError {
	safe := &APIError{StatusCode: apiErr.StatusCode}
	for _, detail := range apiErr.Errors {
		switch detail.Code {
		case "no_authentication_information", "access_token_is_not_active_or_invalid":
			if apiErr.StatusCode != http.StatusUnauthorized {
				continue
			}
		case "insufficient_scope", "invalid_scope":
		default:
			continue
		}
		if !containsSecret(detail.Code, secrets) {
			safe.Errors = []model.ErrorDetail{{Code: detail.Code}}
			return safe
		}
	}
	return safe
}
