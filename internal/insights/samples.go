package insights

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
)

// samples stores the exact per-call timings in a projection. The indexer
// writes compact integer arrays. Allocate them once instead of growing a
// slice reflectively for each row. Let encoding/json handle other forms.
type samples []int64

func (s *samples) UnmarshalJSON(data []byte) error {
	if len(data) < 3 || data[0] != '[' {
		return json.Unmarshal(data, (*[]int64)(s))
	}
	// encoding/json validates syntax before invoking this method.
	comma := []byte(",")
	values := make(samples, 0, bytes.Count(data, comma)+1)
	for token := range bytes.SplitSeq(data[1:len(data)-1], comma) {
		n, err := strconv.ParseInt(string(token), 10, 64)
		if err != nil {
			return json.Unmarshal(data, (*[]int64)(s))
		}
		values = append(values, n)
	}
	*s = values
	return nil
}

// Doubling on growth reduces copying when merging thousands of runs.
// Always reserve enough for the incoming batch, even on a large fan-out.
func (s *samples) add(values ...int64) {
	if len(values) > cap(*s)-len(*s) {
		*s = slices.Grow(*s, max(len(*s), len(values)))
	}
	*s = append(*s, values...)
}
