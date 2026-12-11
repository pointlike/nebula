// Package prometheus exposes Nebula's aggregate metrics in Prometheus text
// format. It needs no registry and does not start a server.
package prometheus

import (
	"bufio"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"nebula/internal/telemetry"
)

// Handler takes one snapshot per scrape. Collection finishes before any
// response bytes are written, so a slow reader cannot hold scheduler locks.
func Handler(snapshot func() telemetry.Snapshot) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			return
		}
		out := exposition{w: bufio.NewWriter(w)}
		snapshot().Visit(out.sample)
		_ = out.w.Flush()
	})
}

var (
	escapeHelp  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
	escapeLabel = strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`)
)

type exposition struct {
	w      *bufio.Writer
	family string
	keys   []string
}

func (e *exposition) sample(name, help, kind string, labels map[string]string, value float64) {
	family := name
	if kind == "histogram" {
		// _bucket, _sum and _count share the base family's HELP and TYPE.
		family = name[:strings.LastIndexByte(name, '_')]
	}
	w := e.w
	if family != e.family {
		e.family = family
		w.WriteString("# HELP ")
		w.WriteString(family)
		w.WriteByte(' ')
		w.WriteString(escapeHelp.Replace(help))
		w.WriteString("\n# TYPE ")
		w.WriteString(family)
		w.WriteByte(' ')
		w.WriteString(kind)
		w.WriteByte('\n')
	}

	w.WriteString(name)
	if len(labels) != 0 {
		e.keys = e.keys[:0]
		for key := range labels {
			e.keys = append(e.keys, key)
		}
		slices.Sort(e.keys)
		sep := byte('{')
		for _, key := range e.keys {
			w.WriteByte(sep)
			w.WriteString(key)
			w.WriteString(`="`)
			w.WriteString(escapeLabel.Replace(labels[key]))
			w.WriteByte('"')
			sep = ','
		}
		w.WriteByte('}')
	}
	w.WriteByte(' ')
	w.Write(strconv.AppendFloat(w.AvailableBuffer(), value, 'g', -1, 64))
	w.WriteByte('\n')
}
