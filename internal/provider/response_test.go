package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestStrictResponse(t *testing.T) {
	const expiry = `"expiresAt":"2099-01-02T03:04:05Z"`
	for _, tc := range [][2]string{
		{"resolve", `[]`},
		{"resolve", `{"value":"eA=="} {}`},
		{"resolve", `{"value":"eA==","v\u0061lue":"eA=="}`},
		{"resolve", `{"Value":"eA=="}`},
		{"resolve", `{"value":"eA==","version":null}`},
		{"resolve", `{"value":"eA==","version":"\ud800"}`},
		{"resolve", `{"value":"eA==","version":"` + "\xff" + `"}`},
		{"resolve", `{"value":"eA==","extra":"private"}`},
		{"resolve", `{"value":""}`},
		{"resolve", `{"value":"eA="}`},
		{"resolve", `{"value":"eA==\n"}`},
		{"resolve", `{"value":"eB=="}`}, // nonzero padding bits
		{"resolve", `{"value":"eA==","expiresAt":"0001-01-01T00:00:00Z"}`},
		{"resolve", `{"value":"eA==","expiresAt":"2099-01-02T03:04:05+24:00"}`},
		{"resolve", `{"error":{"code":"denied","message":"private"}}`},
		{"resolve", `{"error":{"code":"denied","c\u006fde":"invalid"}}`},
		{"resolve", `{"error":{"code":"denied"},"value":"eA=="}`},
		{"resolve", `{"value":"eA==","error":{"code":"denied"}}`},
		{"acquire", `{"value":"eA==","lease":"id"}`},
		{"acquire", `{"value":"eA==","lease":"id","expiresAt":"2000-01-01T00:00:00Z"}`},
		{"acquire", `{"value":"eA==",` + expiry + `}`},
		{"acquire", `{"value":"eA==","lease":"",` + expiry + `}`},
		{"acquire", `{"lease":"id",` + expiry + `}`},
		{"renew", `{}`},
		{"renew", `{"lease":"new",` + expiry + `}`},
		{"renew", `{"value":"eA==",` + expiry + `}`},
		{"renew", `{` + expiry + `,` + expiry + `}`},
		{"check", `{"ok":false}`},
		{"check", `{"ok":true,"ok":true}`},
		{"revoke", `{"ok":true,"value":"eA=="}`},
	} {
		got, err := decodeResponse(tc[0], []byte(tc[1]))
		if !errors.Is(err, errResponse) || got.Value != nil || got.Lease != "" || got.Version != "" || !got.ExpiresAt.IsZero() {
			t.Errorf("%s %q: %+v, %v", tc[0], tc[1], got, err)
		}
	}
}

func TestResponseSizeLimits(t *testing.T) {
	value := bytes.Repeat([]byte{0xfe}, MaxValue)
	reply := func(v []byte) string {
		return `{"value":"` + base64.StdEncoding.EncodeToString(v) + `","expiresAt":"2099-01-02T03:04:05Z"}`
	}
	exact := reply(value)
	exact += strings.Repeat(" ", maxResponse-len(exact))
	if got, err := decodeResponse("resolve", []byte(exact)); err != nil || !bytes.Equal(got.Value, value) || got.ExpiresAt.IsZero() {
		t.Fatalf("at limit: %d bytes, %v", len(got.Value), err)
	}
	for _, oversized := range []string{exact + " ", reply(append(value, 1))} {
		if _, err := decodeResponse("resolve", []byte(oversized)); !errors.Is(err, errResponse) {
			t.Errorf("oversized result: %v", err)
		}
	}
}

func TestDiagnosticOnlyRecognizesTrustedErrors(t *testing.T) {
	wrap := func(err error) error {
		return errors.Join(fmt.Errorf("private selector: %w", err), errors.New("private cleanup"))
	}
	for _, code := range []string{"not_found", "denied", "unavailable", "unsupported", "invalid"} {
		_, err := decodeResponse("check", []byte(`{"error":{"code":"`+code+`"}}`))
		if got := Diagnostic(wrap(err)); got != "secret provider: "+code {
			t.Errorf("%s: %q", code, got)
		}
	}
	for _, err := range []error{errRequest, errProcess, errResponse, context.Canceled, context.DeadlineExceeded} {
		if got := Diagnostic(wrap(err)); got != err.Error() {
			t.Errorf("%v: %q", err, got)
		}
	}
	for _, text := range []string{"private credentials", "secret provider: denied", errResponse.Error(), context.Canceled.Error()} {
		if got := Diagnostic(wrap(errors.New(text))); got != "cannot acquire requested bindings" {
			t.Errorf("untrusted error: %q", got)
		}
	}
}
