package artifact

import (
	"bytes"
	"encoding/json"
)

// Digests conservatively marks canonical references anywhere in a JSON value,
// including nested user inputs. Do not retain the payload or require a schema.
func Digests(data []byte, visit func(string)) {
	const prefix = "sha256:"
	const size = len(prefix) + 64
	if len(data) < size {
		return
	}
	scan := func(b []byte) {
		for len(b) >= size {
			at := bytes.Index(b, []byte(prefix))
			if at < 0 || len(b)-at < size {
				break
			}
			d := b[at : at+size]
			b = b[at+len(prefix):]
			valid := true
			for _, c := range d[len(prefix):] {
				if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
					valid = false
					break
				}
			}
			if valid {
				visit(string(d))
			}
		}
	}
	scan(data)
	if !bytes.Contains(data, []byte(`\u`)) {
		return
	}
	// JSON from outside the VM may spell even an ASCII digest using escapes.
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	for {
		t, err := d.Token()
		if err != nil {
			return
		}
		if s, ok := t.(string); ok {
			scan([]byte(s))
		}
	}
}
