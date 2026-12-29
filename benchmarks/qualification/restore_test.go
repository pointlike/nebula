package qualification

import (
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"
)

// The runner owns Docker resources and their cleanup. After stopping all
// writers, request the single restore over its private scratch socket.
func restoreBackends(t *testing.T) string {
	t.Helper()
	c, err := net.DialTimeout("unix", os.Getenv("NEBULA_QUALIFY_RESTORE"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := json.NewDecoder(c).Decode(&ok); err != nil || !ok {
		t.Fatal("backend restore failed")
	}
	return os.Getenv("NEBULA_TEST_POSTGRES")
}
