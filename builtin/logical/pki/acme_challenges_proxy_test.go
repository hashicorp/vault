package pki

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAcmeValidateHTTP01ChallengeUsesHTTPProxy(t *testing.T) {
	const (
		token      = "proxy-test-token-1234567890"
		thumbprint = "proxy-test-thumbprint-abcdef"
	)
	expectedKeyAuthz := token + "." + thumbprint

	var proxyHits atomic.Int32
	var receivedURL string

	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		receivedURL = r.URL.String()
		_, _ = w.Write([]byte(expectedKeyAuthz))
	}))
	defer proxyServer.Close()

	t.Setenv("HTTP_PROXY", proxyServer.URL)
	t.Setenv("http_proxy", proxyServer.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	isValid, err := ValidateHTTP01Challenge("acme-proxy-target.invalid", token, thumbprint, &acmeConfigEntry{
		ChallengePermittedIPRanges: []string{"127.0.0.1/32", "::1/128"},
	})
	if err != nil {
		t.Fatalf("expected HTTP-01 validation via HTTP_PROXY to succeed, got error: %v", err)
	}
	if !isValid {
		t.Fatalf("expected HTTP-01 validation via HTTP_PROXY to be valid")
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("expected HTTP proxy to receive exactly 1 request, got %d", proxyHits.Load())
	}
	wantURL := "http://acme-proxy-target.invalid/.well-known/acme-challenge/" + token
	if receivedURL != wantURL {
		t.Fatalf("proxy received URL %q, want %q", receivedURL, wantURL)
	}
}
