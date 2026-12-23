package pure

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCopyStopsOnCancelDuringReauth(t *testing.T) {
	copies := map[string]func(context.Context, *RestClient) error{
		"volume": func(ctx context.Context, c *RestClient) error { return c.CopyVolume(ctx, "src", "dst") },
		"file":   func(ctx context.Context, c *RestClient) error { return c.CopyFile(ctx, "sd", "sp", "td", "tp") },
	}
	for name, copyFn := range copies {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			release := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/login") {
					cancel()
					<-release
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer server.Close()
			defer close(release)
			client := &RestClient{
				hostname:   strings.TrimPrefix(server.URL, "https://"),
				httpClient: server.Client(),
				apiV2:      "2.26",
			}

			done := make(chan error, 1)
			go func() { done <- copyFn(ctx, client) }()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected a cancellation error, got %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("copy still waiting for the login 5s after cancellation")
			}
		})
	}
}
