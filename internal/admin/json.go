package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"
)

// The standard decoder merges duplicate fields, silently replaces duplicate
// map keys and accepts null as a zero value. None is a safe way to express a
// whole-resource replacement (e.g. null would clear a project's restrictions).
func (c *Config) UnmarshalJSON(data []byte) error {
	type plain Config
	var v plain
	if err := decode(data, &v); err != nil {
		return err
	}
	*c = Config(v)
	return nil
}

func (r *Request) UnmarshalJSON(data []byte) error {
	type plain Request
	var v plain
	if err := decode(data, &v); err != nil {
		return err
	}
	*r = Request(v)
	return nil
}

// The version, request and displayed changes must also be unambiguous in
// their envelopes. In particular a saved plan may be reviewed outside Go.
func (e *Edit) UnmarshalJSON(data []byte) error {
	type plain Edit
	var v plain
	if err := decode(data, &v); err != nil {
		return err
	}
	*e = Edit(v)
	return nil
}

func (p *Plan) UnmarshalJSON(data []byte) error {
	type plain Plan
	var v plain
	if err := decode(data, &v); err != nil {
		return err
	}
	*p = Plan(v)
	return nil
}

func decode(data []byte, dst any) error {
	return decodeConfig(data, dst, nil)
}

// DecodeDeployment uses the same duplicate and null checks as administrative
// declarations. Deployment files additionally require exact JSON field names.
func DecodeDeployment[T any](data []byte, dst *T) error {
	return decodeConfig(data, dst, reflect.TypeFor[T]())
}

func decodeConfig(data []byte, dst any, exact reflect.Type) error {
	if !utf8.Valid(data) {
		return errors.New("expected UTF-8 configuration")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if exact != nil && d.Decode(new(any)) != io.EOF {
		return errors.New("expected a single configuration document")
	}
	return checkValue(json.NewDecoder(bytes.NewReader(data)), "", exact)
}

// Deployment objects are tagged structs or maps keyed by resource ID.
func deploymentField(t reflect.Type, key string) (reflect.Type, error) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Map {
		return t.Elem(), nil
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == key {
			return f.Type, nil
		}
	}
	return nil, fmt.Errorf("unknown configuration field %.100q (names are case-sensitive)", key)
}

// Syntax and types have already been checked. Check positive settings while
// the distinction between an omitted field and an explicit zero still exists.
func checkValue(d *json.Decoder, field string, exact reflect.Type) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	switch t {
	case nil:
		return errors.New("null is not a configuration value")
	case float64(0):
		for _, name := range []string{"maxRuns", "maxReady", "maxPendingEvents", "maxPendingBytes", "auditRetentionDays", "deliveryRetentionDays"} {
			if strings.EqualFold(field, name) {
				return fmt.Errorf("%s must be positive", name)
			}
		}
	case json.Delim('{'):
		ids := field == "queues" || field == "pools" || field == "projects"
		seen := map[string]bool{}
		for d.More() {
			token, _ := d.Token()
			key := token.(string)
			var child reflect.Type
			if exact != nil {
				child, err = deploymentField(exact, key)
				if err != nil {
					return err
				}
			} else if !ids {
				key = strings.ToLower(key)
			}
			if seen[key] {
				return fmt.Errorf("duplicate field or resource %.100q", key)
			}
			seen[key] = true
			if ids {
				key = "" // A resource ID may itself be "queues".
			}
			if err := checkValue(d, key, child); err != nil {
				return err
			}
		}
		_, err = d.Token()
	case json.Delim('['):
		for d.More() {
			if err := checkValue(d, "", nil); err != nil {
				return err
			}
		}
		_, err = d.Token()
	}
	return err
}
