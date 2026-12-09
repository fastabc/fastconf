package providerhttp

import (
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	c := HTTPClient(5 * time.Second)
	if c.Timeout != 5*time.Second {
		t.Fatalf("timeout = %v; want 5s", c.Timeout)
	}
	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v; want http.ErrUseLastResponse", err)
	}
}
