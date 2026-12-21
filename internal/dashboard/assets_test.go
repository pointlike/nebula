package dashboard_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"nebula/internal/dashboard"
)

func TestEmbeddedDashboard(t *testing.T) {
	handler := dashboard.Assets()
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Fatalf("GET %s: status %d, %d bytes", path, w.Code, w.Body.Len())
		}
		return w.Body.String()
	}

	// Follow Vite's hashed entry points instead of hard-coding asset names.
	page := get("/")
	links := regexp.MustCompile(`(?:src|href)="(/[^"]+)"`)
	var js, css bool
	for _, link := range links.FindAllStringSubmatch(page, -1) {
		get(link[1])
		js = js || strings.HasSuffix(link[1], ".js")
		css = css || strings.HasSuffix(link[1], ".css")
	}
	if !js || !css {
		t.Fatal("embedded dashboard is missing its built script or stylesheet")
	}
}
