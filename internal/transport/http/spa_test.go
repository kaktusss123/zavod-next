package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestNewSPAHandlerIndexNoCacheAndStaticAssets(t *testing.T) {
	t.Parallel()

	staticFS := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<!doctype html><html></html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('ok');")},
	}
	handler := NewSPAHandler(staticFS)

	for _, tc := range []struct {
		name   string
		method string
		target string
	}{
		{name: "root GET", method: http.MethodGet, target: "/"},
		{name: "root HEAD", method: http.MethodHead, target: "/"},
		{name: "client route fallback", method: http.MethodGet, target: "/sessions/node-1/sess-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
				t.Fatalf("Cache-Control = %q, want %q", got, "no-cache")
			}
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
				t.Fatalf("Content-Type = %q, want text/html", got)
			}
			if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
				t.Fatalf("X-Frame-Options = %q, want DENY", got)
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
				t.Fatalf("Content-Security-Policy = %q, want frame-ancestors 'none'", got)
			}
		})
	}

	t.Run("static asset does not force index no-cache", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got == "no-cache" {
			t.Fatalf("static asset unexpectedly received Cache-Control: no-cache")
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Fatalf("static asset X-Frame-Options = %q, want DENY", got)
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != "frame-ancestors 'none'" {
			t.Fatalf("static asset Content-Security-Policy = %q, want frame-ancestors 'none'", got)
		}
	})

	t.Run("api routes return JSON 404", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/does-not-exist", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})
}
