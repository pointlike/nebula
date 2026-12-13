package provider

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Includes the base64 expansion of MaxValue, metadata and all whitespace.
const maxResponse = 128 << 10

// time.Parse alone also accepts a one-digit hour, comma fractions and
// out-of-range zone offsets.
var expiryFormat = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$`)

// Decode exact, operation-specific fields. Struct decoding would silently
// accept case aliases, duplicates, nulls and fields from another operation.
func decodeResponse(operation string, data []byte) (Result, error) {
	if len(data) > maxResponse || !utf8.Valid(data) || !json.Valid(data) {
		return Result{}, errResponse
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if start, _ := d.Token(); start != json.Delim('{') {
		return Result{}, errResponse
	}
	var result Result
	seen := make(map[string]bool)
	for d.More() {
		token, _ := d.Token()
		key := token.(string)
		if seen[key] {
			return Result{}, errResponse
		}
		seen[key] = true
		if key == "error" && len(seen) == 1 {
			return Result{}, providerError(d)
		}
		if operation == "check" || operation == "revoke" {
			if ok, _ := d.Token(); key != "ok" || ok != true || d.More() {
				return Result{}, errResponse
			}
			return Result{}, nil
		}
		var s string
		if d.Decode(&s) != nil || s == "" || strings.ContainsRune(s, utf8.RuneError) {
			return Result{}, errResponse
		}
		switch {
		case key == "value" && operation != "renew":
			if len(s) > base64.StdEncoding.EncodedLen(MaxValue) || strings.ContainsAny(s, "\r\n") {
				return Result{}, errResponse
			}
			value, err := base64.StdEncoding.Strict().DecodeString(s)
			if err != nil || len(value) > MaxValue {
				return Result{}, errResponse
			}
			result.Value = value
		case key == "version" && operation != "renew":
			result.Version = s
		case key == "lease" && operation == "acquire":
			result.Lease = s
		case key == "expiresAt":
			expiry, err := time.Parse(time.RFC3339, s)
			if err != nil || !expiryFormat.MatchString(s) {
				return Result{}, errResponse
			}
			result.ExpiresAt = expiry
		default:
			return Result{}, errResponse
		}
	}
	if operation != "renew" && !seen["value"] || operation == "acquire" && !seen["lease"] {
		return Result{}, errResponse
	}
	if (operation != "resolve" || seen["expiresAt"]) && !result.ExpiresAt.After(time.Now()) {
		return Result{}, errResponse
	}
	return result, nil
}

// Only a single {error:{code:...}} object can contribute to diagnostics.
func providerError(d *json.Decoder) error {
	if start, _ := d.Token(); start != json.Delim('{') {
		return errResponse
	}
	key, _ := d.Token()
	var code codeError
	if key != "code" || d.Decode(&code) != nil || !ValidCode(string(code)) || d.More() {
		return errResponse
	}
	_, _ = d.Token() // end of error object
	if d.More() {
		return errResponse
	}
	return code
}
