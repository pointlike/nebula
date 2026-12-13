package secrets

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

var errConfig = errors.New("invalid bindings: expected one UTF-8 JSON object with unique fields")

// ValidConfig checks provider fixture configuration against the same
// object grammar as an installed grant, without consulting the host.
func ValidConfig(data []byte) bool {
	_, err := decode(data)
	return err == nil
}

// Decode exact, case-sensitive names, including inside opaque config objects.
// encoding/json's struct decoder merges duplicate fields and case aliases.
// Keep json.Number values intact when canonicalizing configs for pins.
type object map[string]any

func decode(data []byte) (object, error) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, errConfig
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := readValue(d, 0)
	o, ok := v.(object)
	if err != nil || !ok {
		return nil, errConfig
	}
	return o, nil
}

func readValue(d *json.Decoder, depth int) (any, error) {
	t, err := d.Token()
	if err != nil || depth > 64 {
		return nil, errConfig
	}
	switch t {
	case json.Delim('{'):
		o := make(object)
		for d.More() {
			k, _ := d.Token() // syntax checked by json.Valid
			key := k.(string)
			if _, duplicate := o[key]; duplicate || strings.ContainsRune(key, utf8.RuneError) {
				return nil, errConfig
			}
			if o[key], err = readValue(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return o, err
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, err := readValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err = d.Token()
		return a, err
	default:
		if s, ok := t.(string); ok && strings.ContainsRune(s, utf8.RuneError) {
			return nil, errConfig // unpaired surrogate
		}
		return t, nil
	}
}

func (o object) only(keys ...string) bool {
	for k := range o {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return o != nil
}

// An omitted object defaults to {}; an explicit null or wrong type is invalid.
func (o object) sub(key string) object {
	v, present := o[key]
	if !present {
		return object{}
	}
	child, _ := v.(object)
	return child
}

func (o object) text(key string) string {
	s, _ := o[key].(string)
	return s
}
