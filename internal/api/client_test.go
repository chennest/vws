package api

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewValidation(t *testing.T) {
	if _, err := New("ftp://example.com", false); err == nil {
		t.Fatal("expected error for unsupported scheme")
	}
	if _, err := New("http://example.com", false); err == nil {
		t.Fatal("expected error for http without allowInsecureHTTP")
	}
	if _, err := New("https://", false); err == nil {
		t.Fatal("expected error for empty host")
	}
	c, err := New("https://vault.example.com/ ", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if c.BaseURL != "https://vault.example.com" {
		t.Fatalf("BaseURL = %q, want trimmed URL", c.BaseURL)
	}
}

func TestCheckRedirectRejectsDowngradeAndCrossHost(t *testing.T) {
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer httpSrv.Close()

	// Cross-host redirect must be refused even when HTTP is allowed.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpSrv.URL+"/api/sync", http.StatusFound)
	}))
	defer redirectSrv.Close()

	c, err := New(redirectSrv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	c.Token = "secret-token"
	_, err = c.Sync()
	if err == nil || !strings.Contains(err.Error(), "cross-host redirect") {
		t.Fatalf("expected cross-host redirect error, got %v", err)
	}

	// HTTPS -> HTTP downgrade must be refused when allowInsecureHTTP is false.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+r.Host+"/api/sync", http.StatusFound)
	}))
	defer tlsSrv.Close()

	cTLS, err := New(tlsSrv.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	// Trust the test server's self-signed cert while keeping our CheckRedirect.
	cTLS.http.Transport = tlsSrv.Client().Transport
	cTLS.Token = "secret-token"
	_, err = cTLS.Sync()
	if err == nil || !strings.Contains(err.Error(), "insecure URL") {
		t.Fatalf("expected insecure redirect error, got %v", err)
	}
}

func TestLoginInvalidCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"invalid_client"}`, http.StatusBadRequest)
	}))
	defer srv.Close()

	c, err := New(srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Login("user.1", "wrong")
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

func TestHTTPErrorRedaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "sensitive response", http.StatusBadRequest)
	}))
	defer srv.Close()
	c, err := New(srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	_, login := c.Login("user.1", "example")
	_, refresh := c.Refresh("example")
	_, prelogin := c.Prelogin("user@example.com")
	_, sync := c.Sync()
	for _, err := range []error{login, refresh, prelogin, sync} {
		if err == nil || strings.Contains(err.Error(), "sensitive") || !strings.Contains(err.Error(), "400") {
			t.Fatalf("expected only HTTP status, got %v", err)
		}
	}
}

func TestLoginServerErrorNotInvalidCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer srv.Close()

	c, err := New(srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Login("user.1", "sec")
	if err == nil {
		t.Fatal("expected error on 502")
	}
	if errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("502 should not be wrapped as ErrInvalidCredentials: %v", err)
	}
}

func TestReadBoundedRejectsOversizedBody(t *testing.T) {
	oversized := bytes.Repeat([]byte("a"), maxBodyBytes+1)
	resp := &http.Response{Body: io.NopCloser(bytes.NewReader(oversized))}
	_, err := readBounded(resp)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected oversized error, got %v", err)
	}
}
