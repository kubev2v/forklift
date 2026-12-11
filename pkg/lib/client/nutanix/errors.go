package nutanix

import (
	"errors"
	"fmt"
	"strings"
)

const maxErrorBody = 512

// HTTPStatusError reports a non-successful HTTP response, including a bounded
// copy of the response body.
type HTTPStatusError struct {
	StatusCode int
	Body       string
}

func newHTTPStatusError(statusCode int, body []byte) *HTTPStatusError {
	if len(body) > maxErrorBody {
		body = body[:maxErrorBody]
	}
	return &HTTPStatusError{
		StatusCode: statusCode,
		Body:       string(body),
	}
}

func (e *HTTPStatusError) Error() string {
	if body := strings.TrimSpace(e.Body); body != "" {
		return fmt.Sprintf("HTTP status %d: %s", e.StatusCode, body)
	}
	return fmt.Sprintf("HTTP status %d", e.StatusCode)
}

// StatusCode returns the HTTP status code carried by err, including errors
// wrapped by pkg/lib/error.
func StatusCode(err error) (int, bool) {
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode, true
	}
	return 0, false
}
