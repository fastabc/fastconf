// Package providerhttp contains FastConf-owned HTTP transport defaults.
package providerhttp

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPClient keeps credentials and replayable request bodies at their original
// endpoint. A zero timeout permits protocol-specific long polling with context.
func HTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// EscapePath encodes literal key segments once, preserving hierarchy, empty
// segments and trailing slashes. It does not clean or resolve the key.
func EscapePath(key string) string {
	parts := strings.Split(key, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// DrainError allows connection reuse for small error bodies. Never read an
// upgraded connection as a document. The caller still owns Close.
func DrainError(resp *http.Response) {
	if resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	}
}
