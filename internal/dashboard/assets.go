package dashboard

import (
	"io/fs"
	"net/http"
)

// Assets serves only the public sign-in shell and its static resources.
func Assets() http.Handler {
	files, _ := fs.Sub(assets, "dist")
	handler := http.FileServerFS(files)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		handler.ServeHTTP(w, r)
	})
}
