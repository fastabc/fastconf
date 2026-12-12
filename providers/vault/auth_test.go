package vault

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/contracts/providertest"
	"github.com/fastabc/fastconf/internal/providerwatch"
)

func TestAppRoleAuth_LoginAndRenew(t *testing.T) {
	t.Parallel()
	var loginCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/auth/approle/login", func(w http.ResponseWriter, r *http.Request) {
		n := loginCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"auth": map[string]any{
				"client_token":   "tok-" + string(rune('0'+n)),
				"lease_duration": 6, // seconds; renewer will fire ~5s before
			},
		})
	})
	mux.HandleFunc("/v1/secret/data/myapp", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Vault-Token"); got == "" {
			t.Errorf("missing token header")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"data":     map[string]any{"k": "v"},
				"metadata": map[string]any{"version": 1},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	auth := AppRoleAuth(srv.URL, "rid", "sid", srv.Client())
	p, err := New(srv.URL, "myapp", "", WithAuth(auth), WithRenewBefore(5*time.Second), WithInterval(0), WithClient(srv.Client()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mSnapshot, err := p.Load(ctx)
	m := mSnapshot.Map
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if m["k"] != "v" {
		t.Fatalf("unexpected payload %+v", m)
	}
	if loginCalls.Load() != 1 {
		t.Fatalf("login not invoked")
	}

	ch, err := p.Watch(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-ch:
		if event.Reason != "lease-renew" || loginCalls.Load() < 2 {
			t.Fatalf("renewal event=%+v, logins=%d", event, loginCalls.Load())
		}
	case <-time.After(4 * time.Second):
		t.Fatal("auth session did not renew")
	}
}

func TestWithRenewBeforeZeroDisablesSession(t *testing.T) {
	var calls atomic.Int32
	p, err := New("http://vault.invalid", "app", "", WithAuth(AuthFunc(func(context.Context) (string, time.Duration, error) {
		calls.Add(1)
		return "static", time.Second, nil
	})), WithRenewBefore(0), WithInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ensureToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	ch, err := p.Watch(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if ch != nil {
		t.Fatal("renewBefore=0 should disable an interval=0 watch session")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("login calls=%d want 1", got)
	}
}

func TestWatchSessionsCloseAndRenewAgain(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	p, err := New("http://vault.invalid", "app", "", WithAuth(AuthFunc(func(context.Context) (string, time.Duration, error) {
		calls.Add(1)
		return "token", 6 * time.Second, nil
	})), WithRenewBefore(5*time.Second), WithInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	for session := 0; session < 2; session++ {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		from := ""
		if session > 0 {
			from = "previous"
		}
		ch, err := p.Watch(ctx, from)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-ch:
			if event.Reason != "lease-renew" || event.Gap != (from != "") {
				t.Fatalf("session %d: event = %+v", session, event)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("session %d did not renew", session)
		}
		cancel()
		select {
		case _, ok := <-ch:
			if ok {
				t.Fatal("unexpected event after renewal")
			}
		case <-time.After(time.Second):
			t.Fatalf("session %d channel did not close", session)
		}
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("login calls = %d, want initial login and two renewals", got)
	}
}

func TestWatchPollingClosesOnCancel(t *testing.T) {
	p, err := New("http://vault.invalid", "app", "static", WithInterval(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	providertest.AssertWatchClosesOnCancel(t, p, time.Second)
}

func TestRenewFailurePreservesTTLAndRetries(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	retrying, resume := make(chan struct{}), make(chan struct{})
	p, err := New("http://vault.invalid", "app", "token", WithAuth(AuthFunc(func(ctx context.Context) (string, time.Duration, error) {
		if calls.Add(1) == 1 {
			return "", 0, errors.New("temporary login failure")
		}
		close(retrying)
		select {
		case <-resume:
			return "replacement", 20 * time.Second, nil
		case <-ctx.Done():
			return "", 0, ctx.Err()
		}
	})), WithRenewBefore(5*time.Second), WithInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	p.tokenTTL.Store(int64(2 * time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan contracts.Event, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.renewLoop(ctx, providerwatch.ColdPublisher(ctx, out, ""))
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("renew loop did not stop after cancellation")
		}
	}()
	select {
	case <-retrying:
	case <-time.After(3 * time.Second):
		t.Fatalf("renewal did not retry; calls=%d", calls.Load())
	}
	// Entering the second Login proves the failure branch finished. Hold its
	// result until the TTL assertion, so success cannot race this read.
	if got := time.Duration(p.tokenTTL.Load()); got != 2*time.Second {
		t.Fatalf("failed renewal changed TTL to %v", got)
	}
	close(resume)
	select {
	case <-out:
		if got := time.Duration(p.tokenTTL.Load()); got != 20*time.Second || p.loadToken() != "replacement" {
			t.Fatalf("successful retry did not update token and TTL: %v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("renewal did not retry")
	}
}
