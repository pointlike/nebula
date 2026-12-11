package otlp

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"nebula/internal/telemetry"
)

// Convert cumulative Prometheus buckets into OTLP's non-overlapping bucket
// counts. Timestamps, counts and bucketCounts are protobuf JSON int64 strings.
func encodeMetrics(s telemetry.Snapshot, start, end time.Time) []object {
	from, at := strconv.FormatInt(start.UnixNano(), 10), strconv.FormatInt(end.UnixNano(), 10)
	var metrics []object
	groups := map[string]object{}
	// Visit emits one series at a time: ordered buckets through +Inf, sum,
	// then count. Encode attributes just once even for long application labels.
	var histogram object
	var previous uint64
	s.Visit(func(name, help, kind string, labels map[string]string, value float64) {
		if !isFinite(value) {
			return
		}
		if kind == "histogram" {
			switch {
			case strings.HasSuffix(name, "_sum"):
				histogram["sum"] = value
				return
			case strings.HasSuffix(name, "_count"):
				histogram["count"] = strconv.FormatUint(uint64(value), 10)
				histogram = nil
				return
			}
			name = strings.TrimSuffix(name, "_bucket")
			if histogram != nil {
				previous = appendBucket(histogram, labels["le"], previous, uint64(value))
				return
			}
		}
		var attrs []object
		for _, k := range slices.Sorted(maps.Keys(labels)) {
			if kind == "histogram" && k == "le" {
				continue
			}
			attrs = append(attrs, attr(k, labels[k]))
		}
		point := object{"timeUnixNano": at}
		if len(attrs) > 0 {
			point["attributes"] = attrs
		}
		if kind == "histogram" {
			histogram = point
			point["explicitBounds"], point["bucketCounts"] = []float64{}, []string{}
			previous = appendBucket(histogram, labels["le"], 0, uint64(value))
		} else {
			point["asDouble"] = value
		}
		if kind != "gauge" {
			point["startTimeUnixNano"] = from
		}
		group := groups[name]
		if group == nil {
			payload := object{"dataPoints": []object{}}
			field := kind
			if kind != "gauge" {
				payload["aggregationTemporality"] = 2 // cumulative
			}
			if kind == "counter" {
				field, payload["isMonotonic"] = "sum", true
			}
			metrics = append(metrics, object{"name": name, "description": help, field: payload})
			group = payload
			groups[name] = group
		}
		group["dataPoints"] = append(group["dataPoints"].([]object), point)
	})
	return metrics
}

func isFinite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }

func appendBucket(point object, le string, previous, count uint64) uint64 {
	if le != "+Inf" {
		limit, _ := strconv.ParseFloat(le, 64)
		point["explicitBounds"] = append(point["explicitBounds"].([]float64), limit)
	}
	point["bucketCounts"] = append(point["bucketCounts"].([]string), strconv.FormatUint(count-previous, 10))
	return count
}
