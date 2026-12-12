package http

import (
	"context"
	"errors"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastabc/fastconf/contracts"
)

func TestWatch_ReportsPolledRevision(t *testing.T) {
	client := &pollClient{status: 200, body: `{"value":1}`, etag: "v1"}
	p, err := New("poll", "https://config.invalid", nil, WithClient(client), WithInterval(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	*client = pollClient{status: 200, body: `{"value":2}`, etag: "v2"}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	events, err := p.Watch(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for range events {
		}
	}()
	select {
	case event, ok := <-events:
		if !ok || event.Revision != "v2" {
			t.Fatalf("event revision = %q; want v2", event.Revision)
		}
	case <-ctx.Done():
		t.Fatal("no change event")
	}
	if p.etag != "v1" {
		t.Fatal("watch accepted the polled revision before Load")
	}
}

type pollClient struct {
	status      int
	body, etag  string
	err         error
	contentType string
}

func (c *pollClient) Do(*nethttp.Request) (*nethttp.Response, error) {
	if c.err != nil {
		return nil, c.err
	}
	contentType := c.contentType
	if contentType == "" {
		contentType = "application/json"
	}
	return &nethttp.Response{StatusCode: c.status, Body: io.NopCloser(strings.NewReader(c.body)), Header: nethttp.Header{"Content-Type": []string{contentType}, "Etag": []string{c.etag}}}, nil
}

func TestPoll_PreservesAcceptedResponse(t *testing.T) {
	transportErr := errors.New("transport unavailable")
	for _, tc := range []struct {
		name             string
		response         pollClient
		changed, invalid bool
	}{
		{"unchanged body", pollClient{status: 200, body: `{"value":1}`, etag: "v1"}, false, false},
		{"not modified", pollClient{status: 304}, false, false},
		{"changed body", pollClient{status: 200, body: `{"value":2}`, etag: "v1"}, true, false},
		{"changed etag", pollClient{status: 200, body: `{"value":1}`, etag: "v2"}, true, false},
		{"changed content type", pollClient{status: 200, body: `{"value":1}`, etag: "v1", contentType: "application/yaml"}, true, false},
		{"server error", pollClient{status: 500}, false, true},
		{"transport error", pollClient{err: transportErr}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &pollClient{status: 200, body: `{"value":1}`, etag: "v1"}
			p, err := New("poll", "https://config.invalid", nil, WithClient(client))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Load(context.Background()); err != nil {
				t.Fatal(err)
			}
			hash, etag := p.bodyHash, p.etag
			*client = tc.response
			for range 2 {
				changed, revision, err := p.poll(context.Background())
				if changed != tc.changed || (err != nil) != tc.invalid {
					t.Fatalf("poll=%v, %v; want changed=%v, error=%v", changed, err, tc.changed, tc.invalid)
				}
				if tc.response.err != nil && !errors.Is(err, transportErr) {
					t.Fatalf("poll lost transport cause: %v", err)
				}
				if changed && revision != tc.response.etag {
					t.Fatalf("polled revision = %q; want %q", revision, tc.response.etag)
				}
				if p.bodyHash != hash || p.etag != etag {
					t.Fatal("poll accepted a response before Load")
				}
			}
			if tc.changed {
				if _, err := p.Load(context.Background()); err != nil {
					t.Fatal(err)
				}
				if changed, _, err := p.poll(context.Background()); changed || err != nil {
					t.Fatalf("accepted response still changed: %v, %v", changed, err)
				}
			}
		})
	}
}

const (
	serveOK int32 = iota
	serveError
	serveHang
)

// The handler sees transitions, not every failed tick: one error when polls
// start failing, nil on recovery, nothing for a canceled watch.
func TestWatch_ReportsPollFailureTransitions(t *testing.T) {
	var mode atomic.Int32
	hits := make(chan struct{}, 1)
	hung := make(chan struct{}, 1)
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		switch mode.Load() {
		case serveHang:
			signal(hung)
			<-r.Context().Done()
			return
		case serveError:
			w.WriteHeader(500)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", "v1")
			_, _ = w.Write([]byte(`{"value":1}`))
		}
		signal(hits)
	}))
	defer srv.Close()

	reports := make(chan error, 16)
	p, err := New("poll", srv.URL, nil, WithInterval(time.Millisecond),
		WithErrorHandler(func(err error) { reports <- err }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	mode.Store(serveError)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, err := p.Watch(ctx, "")
	if err != nil {
		t.Fatal(err)
	}

	if err := nextReport(t, reports); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("first report = %v; want the 500 error", err)
	}
	// The loop is sequential: each poll is reported before the next request,
	// so three more requests mean at least two more failed polls were handled.
	assertQuiet(t, hits, reports)

	mode.Store(serveOK)
	if err := nextReport(t, reports); err != nil {
		t.Fatalf("recovery report = %v; want nil", err)
	}
	assertQuiet(t, hits, reports)

	// Cancel while a request is in flight: the resulting error is not a
	// polling failure.
	mode.Store(serveHang)
	wait(t, hung)
	cancel()
	for range events {
	}
	if len(reports) != 0 {
		t.Fatalf("canceled watch reported %v", <-reports)
	}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func wait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a request")
	}
}

func nextReport(t *testing.T, reports <-chan error) error {
	t.Helper()
	select {
	case err := <-reports:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("no report")
		return nil
	}
}

func assertQuiet(t *testing.T, hits <-chan struct{}, reports <-chan error) {
	t.Helper()
	for range 3 {
		wait(t, hits)
	}
	if len(reports) != 0 {
		t.Fatalf("unexpected report %v", <-reports)
	}
}

func TestWatchGapBelongsToSubscription(t *testing.T) {
	client := &pollClient{status: 200, body: `{"value":2}`, etag: "r2"}
	p, err := New("poll", "https://config.invalid", nil, WithClient(client), WithInterval(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	fresh, err := p.Watch(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := p.Watch(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	// With no Load, the unaccepted change is delivered again. Only the first
	// successfully queued event of a cold subscription carries the gap.
	for i := range 2 {
		for _, tc := range []struct {
			ch  <-chan contracts.Event
			gap bool
		}{{fresh, false}, {restarted, i == 0}} {
			select {
			case e, ok := <-tc.ch:
				if !ok || e.Revision != "r2" || e.Gap != tc.gap {
					t.Fatalf("event %d: %+v, want gap=%t", i, e, tc.gap)
				}
			case <-ctx.Done():
				t.Fatal("missing event")
			}
		}
	}
}
