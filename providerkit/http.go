package providerkit

import (
	"context"
	"net/http"
	"time"
)

// Doer executes an HTTP request.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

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

// PollReporter passes polling failure transitions to an optional handler: the
// error when polls start failing and nil on the first success after that.
// Errors after ctx is canceled are not polling failures. Use one value per
// polling goroutine; it is not safe for concurrent use.
type PollReporter struct {
	Handler func(error)
	failing bool
}

// Report records the result of one poll.
func (r *PollReporter) Report(ctx context.Context, err error) {
	if r.Handler == nil || ctx.Err() != nil || (err != nil) == r.failing {
		return
	}
	r.failing = err != nil
	r.Handler(err)
}
