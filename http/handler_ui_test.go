// Copyright IBM Corp. 2016, 2026
// SPDX-License-Identifier: BUSL-1.1

package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandleUIInjectsNonceForHTMLRoutes(t *testing.T) {
	assets := http.FS(fstest.MapFS{
		"index.html":     {Data: []byte("<html><head><title>Vault</title></head><body>app</body></html>")},
		"assets/app.js":  {Data: []byte("console.log('<head>')")},
		"docs/help.html": {Data: []byte("<html><head></head><body>help</body></html>")},
		"robots.txt":     {Data: []byte("User-agent: *\n")},
	})
	ui := http.StripPrefix("/ui/", handleUI(http.FileServer(&UIAssetWrapper{FileSystem: assets}), assets))
	robots := handleUI(http.FileServer(&UIAssetWrapper{FileSystem: assets}), assets)

	const nonce = "test-csp-nonce"
	tests := []struct {
		name        string
		handler     http.Handler
		path        string
		wantNonce   bool
		wantContent string
	}{
		{
			name:        "UI index",
			handler:     ui,
			path:        "/ui/",
			wantNonce:   true,
			wantContent: "Vault",
		},
		{
			name:        "SPA route with dotted secret name",
			handler:     ui,
			path:        "/ui/vault/secrets-engines/kv/kv/appsettings.json/details/edit",
			wantNonce:   true,
			wantContent: "Vault",
		},
		{
			name:        "SPA route ending in dotted secret name",
			handler:     ui,
			path:        "/ui/vault/secrets-engines/kv/kv/appsettings.json",
			wantNonce:   true,
			wantContent: "Vault",
		},
		{
			name:        "static JavaScript asset",
			handler:     ui,
			path:        "/ui/assets/app.js",
			wantNonce:   false,
			wantContent: "console.log('<head>')",
		},
		{
			name:        "missing static asset falls back to index",
			handler:     ui,
			path:        "/ui/assets/old-hash.js",
			wantNonce:   true,
			wantContent: "Vault",
		},
		{
			name:        "static HTML asset",
			handler:     ui,
			path:        "/ui/docs/help.html",
			wantNonce:   true,
			wantContent: "help",
		},
		{
			name:        "robots.txt",
			handler:     robots,
			path:        "/robots.txt",
			wantNonce:   false,
			wantContent: "User-agent: *",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req = req.WithContext(context.WithValue(req.Context(), cspNonceContextKey{}, nonce))
			rec := httptest.NewRecorder()

			tt.handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tt.wantContent) {
				t.Errorf("response body does not contain %q: %q", tt.wantContent, body)
			}
			meta := `<meta name="csp-nonce" content="` + nonce + `">`
			if got := strings.Contains(body, meta); got != tt.wantNonce {
				t.Errorf("response contains nonce meta tag = %v, want %v: %q", got, tt.wantNonce, body)
			}
		})
	}
}
