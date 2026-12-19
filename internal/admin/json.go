package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
	if !utf8.Valid(data) {
		return errors.New("expected UTF-8 configuration")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	return checkValue(json.NewDecoder(bytes.NewReader(data)), false)
}

// The typed decoder above has already checked syntax and bounded nesting.
// Struct fields match case-insensitively; resource IDs are case-sensitive.
func checkValue(d *json.Decoder, ids bool) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	switch t {
	case nil:
		return errors.New("null is not a configuration value")
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			token, _ := d.Token()
			key := token.(string)
			if !ids {
				key = strings.ToLower(key)
			}
			if seen[key] {
				return fmt.Errorf("duplicate field or resource %.100q", key)
			}
			seen[key] = true
			names := !ids && (key == "queues" || key == "pools" || key == "projects")
			if err := checkValue(d, names); err != nil {
				return err
			}
		}
		_, err = d.Token()
	case json.Delim('['):
		for d.More() {
			if err := checkValue(d, false); err != nil {
				return err
			}
		}
		_, err = d.Token()
	}
	return err
}
