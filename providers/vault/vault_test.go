package vault

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/providerwatch"
	"github.com/fastabc/fastconf/internal/testutil"
)

func dataResponse(version int, data map[string]any) []byte {
	body := map[string]any{
		"data": map[string]any{
			"data":     data,
			"metadata": map[string]any{"version": version},
		},
	}
	b, _ := json.Marshal(body)
	return b
}

func metadataResponse(version int) []byte {
	body := map[string]any{
		"data": map[string]any{"current_version": version},
	}
	b, _ := json.Marshal(body)
	return b
}

func TestProvider_LoadExpandsKeys(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Header.Get("X-Vault-Token") != "tok" {
			t.Fatalf("missing token header")
		}
		if _, err := w.Write(dataResponse(3, map[string]any{
			"database.dsn":  "postgres://x",
			"database.pool": "10",
			"flat":          "ok",
		})); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()

	p, err := New(srv.URL, "myapp/cfg", "tok")
	if err != nil {
		t.Fatal(err)
	}
	gotSnapshot, err := p.Load(context.Background())
	got := gotSnapshot.Map
	if err != nil {
		t.Fatal(err)
	}
	db, _ := got["database"].(map[string]any)
	if db == nil || db["dsn"] != "postgres://x" || db["pool"] != "10" {
		t.Fatalf("expand failed: %+v", got)
	}
	if got["flat"] != "ok" {
		t.Fatalf("flat key lost: %+v", got)
	}
}

func TestProvider_WatchOnVersionBump(t *testing.T) {
	var version atomic.Int64
	version.Store(1)
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		v := int(version.Load())
		switch r.URL.Path {
		case "/v1/secret/data/cfg":
			if _, err := w.Write(dataResponse(v, map[string]any{"k": "v"})); err != nil {
				t.Error(err)
			}
		case "/v1/secret/metadata/cfg":
			if _, err := w.Write(metadataResponse(v)); err != nil {
				t.Error(err)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	p, err := New(srv.URL, "cfg", "tok", WithInterval(20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"initial watch", "restart before loading"} {
		from := ""
		if name == "restart before loading" {
			from = "1"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			ch, err := p.Watch(ctx, from)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				cancel()
				for range ch {
				}
			}()

			// The first session observes the new version but never loads it.
			// The next session should still announce the pending version.
			version.Store(2)
			select {
			case ev := <-ch:
				if ev.Reason != "vault-version" || ev.Gap != (from != "") {
					t.Fatalf("from=%q event=%+v", from, ev)
				}
			case <-ctx.Done():
				t.Fatal("no version event")
			}
		})
	}
}

func TestProvider_ErrorStatus(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		w.WriteHeader(403)
		if _, err := w.Write([]byte(`{"errors":["denied"]}`)); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	p, err := New(srv.URL, "x", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

func TestNew_Validation(t *testing.T) {
	for _, c := range []struct{ a, p, t string }{{"", "p", "t"}, {"x", "", "t"}, {"x", "p", ""}} {
		if _, err := New(c.a, c.p, c.t); err == nil {
			t.Fatalf("expected error for %+v", c)
		}
	}
	if _, err := New("http://x", "p", "", WithInterval(10*time.Second)); err == nil {
		t.Fatal("expected error for empty token with non-auth option")
	}
}

func TestProvider_WatchDisabled(t *testing.T) {
	p, err := New("http://x", "p", "t", WithInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Watch(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if ch != nil {
		t.Fatalf("want nil channel when interval=0")
	}
}

// TestProvider_TokenRaceDuringRotation guards against a regression of
// the data race where readData / readMetadataVersion read p.token
// without the lock that renewLoop / ensureToken hold while writing.
// Run with `go test -race`; without loadToken's mutex, the race
// detector flags this reliably.
func TestProvider_TokenRaceDuringRotation(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		_, _ = w.Write(dataResponse(1, map[string]any{"k": "v"}))
	}))
	defer srv.Close()

	p, err := New(srv.URL, "cfg", "initial-token")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	// Readers: hammer Load (which calls loadToken under the lock).
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				_, _ = p.Load(ctx)
			}
		}()
	}
	// Writer: simulate the auth renewer rotating the token under p.mu.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; ctx.Err() == nil; n++ {
			p.mu.Lock()
			p.token = fmt.Sprintf("rotated-%d", n)
			p.mu.Unlock()
		}
	}()
	wg.Wait()
}

// A dropped
// event must NOT permanently advance p.version, otherwise the next tick
// sees v==old and the config update is silently lost until the remote
// bumps the version again.
func TestProvider_WatchLoopRetriesAfterBackpressure(t *testing.T) {
	var version atomic.Int64
	version.Store(1)
	requests := make(chan struct{}, 16)
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		v := int(version.Load())
		switch r.URL.Path {
		case "/v1/secret/data/cfg":
			_, _ = w.Write(dataResponse(v, map[string]any{"k": "v"}))
		case "/v1/secret/metadata/cfg":
			select {
			case requests <- struct{}{}:
			default:
			}
			_, _ = w.Write(metadataResponse(v))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	p, err := New(srv.URL, "cfg", "tok", WithInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Pre-fill the event channel so the first watchLoop send falls into
	// the non-blocking-default drop branch.
	out := make(chan contracts.Event, 1)
	out <- contracts.Event{Source: "pre-fill"}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); p.watchLoop(ctx, providerwatch.ColdPublisher(ctx, out, "")) }()
	defer func() { cancel(); <-done }()

	// Bump remote version while the channel is still full — watchLoop
	// should detect the change but drop the send and leave p.version
	// alone.
	version.Store(2)

	// A second poll proves the first response was processed while the queue was full.
	for range 2 {
		select {
		case <-requests:
		case <-time.After(3 * time.Second):
			t.Fatal("metadata poll did not run")
		}
	}

	// Drain the pre-fill so the channel has room.
	<-out

	// Now a subsequent tick must re-emit because p.version was never
	// advanced past 1.
	select {
	case ev := <-out:
		if ev.Reason != "vault-version" {
			t.Fatalf("bad reason %q", ev.Reason)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("event was never re-emitted after channel drained — version got prematurely committed")
	}
}

// A delivered event whose Load fails must not suppress later retries for the
// same remote version.
func TestProvider_WatchRetriesAfterFailedLoad(t *testing.T) {
	var version atomic.Int64
	version.Store(1)
	polled := make(chan struct{})
	var failNext atomic.Bool
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		v := int(version.Load())
		switch r.URL.Path {
		case "/v1/secret/data/cfg":
			if failNext.CompareAndSwap(true, false) {
				w.WriteHeader(500)
				return
			}
			if v == 2 {
				// Hold the retry open across two metadata requests. The watch loop
				// must have processed the first poll before it starts the second.
				for range 2 {
					select {
					case <-polled:
					case <-time.After(time.Second):
						nethttp.Error(w, "metadata poll timed out", nethttp.StatusServiceUnavailable)
						return
					}
				}
			}
			_, _ = w.Write(dataResponse(v, map[string]any{"v": v}))
		case "/v1/secret/metadata/cfg":
			select {
			case polled <- struct{}{}:
			default:
			}
			_, _ = w.Write(metadataResponse(v))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	p, err := New(srv.URL, "cfg", "tok", WithInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan contracts.Event, 1)
	go p.watchLoop(ctx, providerwatch.ColdPublisher(ctx, out, ""))

	failNext.Store(true)
	version.Store(2)
	next := func() {
		t.Helper()
		select {
		case <-out:
		case <-time.After(time.Second):
			t.Fatal("no vault-version event")
		}
	}
	next()
	if _, err := p.Load(context.Background()); err == nil {
		t.Fatal("expected transient load failure")
	}
	next()
	snap, err := p.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Map["v"]; got != json.Number("2") {
		t.Fatalf("v = %v", got)
	}
	// Accepted: no further events for version 2.
	select {
	case <-out:
		t.Fatal("unexpected event after successful load")
	case <-time.After(60 * time.Millisecond):
	}
}

// A Load that started before a notification and read the old version must not
// lift that notification's suppression; only a Load started afterwards can.
func TestProvider_WatchIgnoresStaleLoadCompletion(t *testing.T) {
	var version atomic.Int64
	version.Store(1)
	polled := make(chan struct{})
	var blockNext atomic.Bool
	entered, gate := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		v := int(version.Load())
		switch r.URL.Path {
		case "/v1/secret/data/cfg":
			if blockNext.CompareAndSwap(true, false) {
				// The read observed v before the version bump.
				close(entered)
				<-gate
			}
			_, _ = w.Write(dataResponse(v, map[string]any{"v": v}))
		case "/v1/secret/metadata/cfg":
			select {
			case polled <- struct{}{}:
			default:
			}
			_, _ = w.Write(metadataResponse(v))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	p, err := New(srv.URL, "cfg", "tok", WithInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	blockNext.Store(true)
	staleDone := make(chan error, 1)
	go func() {
		_, err := p.Load(context.Background())
		staleDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("stale Load did not start")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan contracts.Event, 1)
	done := make(chan struct{})
	go func() { defer close(done); p.watchLoop(ctx, providerwatch.ColdPublisher(ctx, out, "")) }()
	defer func() { cancel(); <-done }()

	version.Store(2)
	select {
	case <-out:
	case <-time.After(3 * time.Second):
		t.Fatal("no vault-version event")
	}

	close(gate)
	if err := <-staleDone; err != nil {
		t.Fatal(err)
	}
	// Both polls start after the stale Load returned. The watch loop finishes
	// handling the first one before it issues the second.
	for range 2 {
		select {
		case <-polled:
		case <-time.After(3 * time.Second):
			t.Fatal("metadata poll did not run")
		}
	}
	select {
	case <-out:
		t.Fatal("stale Load completion re-announced version 2")
	default:
	}
}

func TestCredentialRedirectIsolation(t *testing.T) {
	testutil.CredentialRedirects(t, "X-Vault-Token", `{"data":{"data":{"value":"ok"},"metadata":{"version":1}}}`, func(t *testing.T, origin *httptest.Server) contracts.Provider {
		t.Helper()
		p, err := New(origin.URL, "app", "canary-token")
		if err != nil {
			t.Fatal(err)
		}
		p.client.(*nethttp.Client).Transport = origin.Client().Transport
		return p
	})
}

func TestInjectedClientIsNotMutated(t *testing.T) {
	client := &nethttp.Client{}
	_, err := New("http://localhost", "app", "token", WithClient(client))
	if err != nil {
		t.Fatal(err)
	}
	if client.CheckRedirect != nil || client.Timeout != 0 || client.Transport != nil {
		t.Fatal("caller client mutated")
	}
}

func TestAppRoleDoesNotReplaySecretOnRedirect(t *testing.T) {
	for _, status := range []int{nethttp.StatusTemporaryRedirect, nethttp.StatusPermanentRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var requests atomic.Int32
			target := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
				requests.Add(1)
				_, _ = fmt.Fprint(w, `{"auth":{"client_token":"token","lease_duration":60}}`)
			}))
			defer target.Close()
			origin := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
				nethttp.Redirect(w, r, target.URL, status)
			}))
			defer origin.Close()
			if _, _, err := AppRoleAuth(origin.URL, "role", "canary-secret", nil).Login(context.Background()); err == nil {
				t.Error("redirect unexpectedly accepted")
			}
			if requests.Load() != 0 {
				t.Fatal("AppRole body replayed across origins")
			}
		})
	}
}

type kvClientFunc func(*nethttp.Request) (*nethttp.Response, error)

func (f kvClientFunc) Do(r *nethttp.Request) (*nethttp.Response, error) { return f(r) }

func TestVaultLiteralPathsAcrossReaders(t *testing.T) {
	paths := []string{
		"/agent/v1/team%20A/KV%25/data/edition%232%3F/book%201",
		"/agent/v1/team%20A/KV%25/metadata/edition%232%3F/book%201",
		"/agent/v1/team%20A/KV%25/data/edition%25/book%201",
	}
	client := kvClientFunc(func(r *nethttp.Request) (*nethttp.Response, error) {
		if len(paths) == 0 || r.URL.EscapedPath() != paths[0] || r.URL.Fragment != "" || r.URL.RawQuery != "" {
			t.Errorf("path=%q", r.URL.EscapedPath())
		}
		if len(paths) > 0 {
			paths = paths[1:]
		}
		return &nethttp.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":{"data":{"title":"ok"},"current_version":2}}`))}, nil
	})
	p, err := New("https://vault.invalid/agent", "edition#2?/book 1", "fixture", WithClient(client), WithMount("/team A/KV%/"), WithMaxBodyBytes(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := p.readMetadataVersion(t.Context()); err != nil || got != 2 {
		t.Fatalf("metadata=%d err=%v", got, err)
	}
	resolver, err := NewResolver("https://vault.invalid/agent", "fixture", WithClient(client), WithMount("/team A/KV%/"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolver.Resolve(t.Context(), "edition%/book 1#title"); err != nil || got != "ok" || len(paths) > 0 {
		t.Fatalf("resolver=%q err=%v remaining=%d", got, err, len(paths))
	}
}

func TestVaultStale403DoesNotClearRotatedToken(t *testing.T) {
	for _, first := range []string{"data", "metadata"} {
		t.Run(first, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			inFlight, release := make(chan struct{}), make(chan struct{})
			var calls, logins atomic.Int32
			client := kvClientFunc(func(r *nethttp.Request) (*nethttp.Response, error) {
				n := calls.Add(1)
				if n == 1 {
					close(inFlight)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				code := 200
				if n <= 2 {
					code = 403
				}
				if (n <= 2 && r.Header.Get("X-Vault-Token") != "initial") || (n > 2 && r.Header.Get("X-Vault-Token") != "renewed") {
					t.Errorf("unexpected token generation at request %d", n)
				}
				return &nethttp.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(`{"data":{"data":{"title":"ok"},"current_version":2}}`))}, nil
			})
			auth := AuthFunc(func(context.Context) (string, time.Duration, error) { logins.Add(1); return "renewed", time.Hour, nil })
			p, err := New("https://vault.invalid", "book", "initial", WithAuth(auth), WithClient(client))
			if err != nil {
				t.Fatal(err)
			}
			read := func(data bool) error {
				if data {
					_, err := p.Load(ctx)
					return err
				}
				_, err := p.readMetadataVersion(ctx)
				return err
			}
			done := make(chan error, 1)
			go func() { done <- read(first == "data") }()
			select {
			case <-inFlight:
			case <-ctx.Done():
				t.Fatal("first request did not start")
			}
			err = read(first != "data")
			close(release)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case err = <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("retry did not finish")
			}
			if logins.Load() != 1 || calls.Load() != 4 {
				t.Fatalf("logins=%d calls=%d", logins.Load(), calls.Load())
			}
		})
	}
}
