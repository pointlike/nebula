package release

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestManifest(t *testing.T) {
	m := Current()
	data, err := json.Marshal(m)
	if err != nil || string(data) != `{"version":"`+version+`","minProtocol":5,"maxProtocol":6,"storage":1,"history":1}` {
		t.Fatalf("unexpected release descriptor: %s (%v)", data, err)
	}
	for _, invalid := range []Manifest{
		{},
		{"", 5, 6, 1, 1},
		{"private/key", 5, 6, 1, 1},
		{"bad\nversion", 5, 6, 1, 1},
		{strings.Repeat("x", 101), 5, 6, 1, 1},
		{"candidate", 0, 6, 1, 1},
		{"candidate", 6, 5, 1, 1},
		{"candidate", 5, 6, 0, 1},
		{"candidate", 5, 6, 1, -1},
	} {
		if invalid.Validate() == nil {
			t.Errorf("accepted invalid manifest: %+v", invalid)
		}
		if v, err := Negotiate(m, invalid); v != 0 || err == nil {
			t.Errorf("negotiated v%d with invalid manifest: %+v", v, invalid)
		}
	}
}

func TestHighestCommonAgentProtocol(t *testing.T) {
	m := Current()
	for _, tc := range []struct {
		peer Manifest
		want int
	}{
		{m, 6},
		{Manifest{"previous", 4, 5, 1, 1}, 5},
		{Manifest{"0.1.1-rc.1+build", 6, 7, 2, 3}, 6},
		{Manifest{"too-old", 1, 4, 1, 1}, 0},
		{Manifest{"too-new", 7, 8, 1, 1}, 0},
	} {
		for _, pair := range [][2]Manifest{{m, tc.peer}, {tc.peer, m}} {
			if got, err := Negotiate(pair[0], pair[1]); got != tc.want || (err != nil) != (tc.want == 0) {
				t.Errorf("negotiating %+v: want v%d, got v%d (%v)", pair, tc.want, got, err)
			}
		}
	}
}
