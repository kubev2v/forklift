package main

import (
	"context"
	"net/http"
	"syscall"
	"testing"
)

func TestEntityDownloadToV3FileURL(t *testing.T) {
	got, ok := entityDownloadToV3FileURL("https://pe.example:9440/entity_download/abc-uuid")
	if !ok {
		t.Fatal("expected rewrite")
	}
	want := "https://pe.example:9440/api/nutanix/v3/images/abc-uuid/file"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if _, ok := entityDownloadToV3FileURL("https://pe.example:9440/api/nutanix/v3/images/abc/file"); ok {
		t.Fatal("v3 /file must not rewrite")
	}
}

func TestEntityDownloadFallback_Preserves401(t *testing.T) {
	raw := "https://pe.example:9440/entity_download/abc-uuid"
	t.Setenv("Cookie", "session=abc")
	_, _, ok := entityDownloadFallback(&statusError{Code: http.StatusUnauthorized, Body: "expired"}, raw)
	if ok {
		t.Fatal("status=401 must not fall back")
	}
}

func TestEntityDownloadFallback_CookiePath(t *testing.T) {
	raw := "https://pe.example:9440/entity_download/abc-uuid"
	wantFile := "https://pe.example:9440/api/nutanix/v3/images/abc-uuid/file"
	t.Setenv("Cookie", "session=abc")
	fileURL, forceBasic, ok := entityDownloadFallback(&statusError{Code: http.StatusServiceUnavailable}, raw)
	if !ok {
		t.Fatal("expected fallback")
	}
	if fileURL != wantFile {
		t.Fatalf("fileURL=%q want %q", fileURL, wantFile)
	}
	if forceBasic {
		t.Fatal("Cookie path must not force Basic Auth against PE")
	}
}

func TestEntityDownloadFallback_BasicAuth(t *testing.T) {
	raw := "https://pe.example:9440/entity_download/abc-uuid"
	wantFile := "https://pe.example:9440/api/nutanix/v3/images/abc-uuid/file"
	t.Setenv("Cookie", "")
	fileURL, forceBasic, ok := entityDownloadFallback(&statusError{Code: http.StatusServiceUnavailable}, raw)
	if !ok {
		t.Fatal("expected fallback")
	}
	if fileURL != wantFile {
		t.Fatalf("fileURL=%q want %q", fileURL, wantFile)
	}
	if !forceBasic {
		t.Fatal("expected Basic Auth when no Cookie is present")
	}
}

func TestEntityDownloadFallback_NonEntityDownload(t *testing.T) {
	_, _, ok := entityDownloadFallback(
		&statusError{Code: http.StatusServiceUnavailable},
		"https://pe.example:9440/api/nutanix/v3/images/abc/file",
	)
	if ok {
		t.Fatal("v3 /file must not fall back")
	}
}

func TestIsRetryable(t *testing.T) {
	if isRetryable(context.Canceled) {
		t.Fatal("context.Canceled must not retry")
	}
	if !isRetryable(context.DeadlineExceeded) {
		t.Fatal("context.DeadlineExceeded (response-header timeout) must retry")
	}
	if !isRetryable(errBodyIdleTimeout) {
		t.Fatal("body idle timeout must retry")
	}
	if !isRetryable(syscall.ECONNRESET) {
		t.Fatal("ECONNRESET must retry")
	}
	if !isRetryable(&statusError{Code: http.StatusTooManyRequests}) {
		t.Fatal("status 429 must retry")
	}
	if isRetryable(&statusError{Code: http.StatusUnauthorized}) {
		t.Fatal("status 401 must not retry")
	}
	if isRetryable(nil) {
		t.Fatal("nil must not retry")
	}
}
