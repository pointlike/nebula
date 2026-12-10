package orchestration

import (
	"fmt"
	"testing"
)

// A v1 run pins the full bundled program. Adding test adapters must not
// invalidate an otherwise identical production pipeline on resume.
func TestEmbeddedSDKFingerprint(t *testing.T) {
	const pipeline = `import { all, pipeline, source, exec, step } from "@nebula/sdk"
const log = step<string>("log")
export default pipeline("example", async () => {
  const tree = source()
  await all([exec("check", { input: tree, argv: ["make"] }), log("checking")])
  return tree
})
`
	p, err := Compile("legacy.ts", pipeline)
	if err != nil {
		t.Fatal(err)
	}
	const want = "9122c2604a80e050d5ab979483e72a8eb6fae3c2675a3777778df58f44143c67"
	if got := fmt.Sprintf("%x", p.digest); got != want {
		t.Fatalf("changed sobek-v1 fingerprint: got %s, want %s", got, want)
	}
}
