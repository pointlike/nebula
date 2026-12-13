package dev

import (
	"testing"

	"nebula/internal/engine"
)

func TestStrictFixtures(t *testing.T) {
	for _, file := range []string{`null`, `{} {}`, `{"steps":{"x":[]}}`, `{"steps":{"x":{"timeout":true}}}`, `{"steps":{"x":{"error":""}}}`, `{"steps":{"x":{"output":null,"error":"x"}}}`, `{"steps":{"x":{"missing":true},"x":{"output":1}}}`, `{"signals":{"x":{"timeout":false}}}`, `{"steps":{"x":{"Output":1}}}`, `{"children":{"":{"error":"oops"}}}`, `{"steps":null}`, `{"inpt":true}`} {
		if _, err := ParseFixtures([]byte(file)); err == nil {
			t.Errorf("accepted %s", file)
		}
	}
	f, err := ParseFixtures([]byte(`{"steps":{"exec":{"output":0},"compile":[{"output":null}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c := map[key]int{}
		v := engine.Invocation{Kind: "step", Handler: "exec", Name: "compile"}
		if r, ok := f.next(v, c); !ok || string(r.Output) != "null" {
			t.Fatal(r)
		}
		if r, ok := f.next(v, c); !ok || !r.Missing {
			t.Fatalf("exhausted sequence fell through: %v", r)
		}
	}
}
