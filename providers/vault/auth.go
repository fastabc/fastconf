package vault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	nethttp "net/http"
	"strings"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/internal/providerhttp"
	"github.com/fastabc/fastconf/providers/support"
)

// Auth abstracts how a Vault token is acquired (and re-acquired). Real deployments rarely use
// static tokens — they bootstrap via AppRole, Kubernetes ServiceAccount, AWS IAM, etc. — and the
// resulting token has a TTL that must be renewed before it expires. Implementations MUST be
// goroutine-safe and SHOULD return a token whose TTL is honoured by the calling Vault instance.
type Auth interface {
	// Login obtains a fresh token. ttl reflects the server-issued TTL;
	// a zero ttl means "non-expiring" (the renewer will skip).
	Login(ctx context.Context) (token string, ttl time.Duration, err error)
}

// AuthFunc adapts a free function to Auth.
type AuthFunc func(context.Context) (string, time.Duration, error)

// Login implements Auth.
func (f AuthFunc) Login(ctx context.Context) (string, time.Duration, error) { return f(ctx) }

// AppRoleAuth posts role_id/secret_id and returns the token and lease TTL, reusing
// Doer across renewals. A supplied Doer must prevent secret-bearing redirects.
// Nil uses an isolated client with a 10 s timeout and redirects disabled.
func AppRoleAuth(addr, roleID, secretID string, client Doer) Auth {
	addr = strings.TrimRight(addr, "/")
	if client == nil {
		client = providerhttp.HTTPClient(10 * time.Second)
	}
	return AuthFunc(func(ctx context.Context) (string, time.Duration, error) {
		body := map[string]string{"role_id": roleID, "secret_id": secretID}
		buf, _ := json.Marshal(body)
		url := fmt.Sprintf("%s/v1/auth/approle/login", addr)
		req, err := nethttp.NewRequestWithContext(ctx, nethttp.MethodPost, url, bytes.NewReader(buf))
		if err != nil {
			return "", 0, support.SafeError("fastconf/vault: approle: request failed", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return "", 0, support.SafeError("fastconf/vault: approle: request failed", err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := support.ReadAllMax(resp.Body, 64<<10)
		if err != nil {
			return "", 0, support.SafeError("fastconf/vault: approle: read failed", err)
		}
		if resp.StatusCode != nethttp.StatusOK {
			return "", 0, support.SafeError(fmt.Sprintf("fastconf/vault: approle: status %d", resp.StatusCode), errors.New(string(raw)))
		}
		var out struct {
			Auth struct {
				ClientToken   string `json:"client_token"`
				LeaseDuration int    `json:"lease_duration"`
			} `json:"auth"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", 0, support.SafeError("fastconf/vault: approle: decode failed", err)
		}
		if out.Auth.ClientToken == "" {
			return "", 0, errors.New("fastconf/vault: approle: empty client_token")
		}
		return out.Auth.ClientToken, time.Duration(out.Auth.LeaseDuration) * time.Second, nil
	})
}

// WithAuth wires an Auth provider in place of the static token passed to New. The Provider will
// Login() once at first use and again when the renewer (see WithRenewBefore) decides the lease is
// too close to expiry.
func WithAuth(a Auth) Option { return func(p *Provider) { p.auth = a } }

// WithRenewBefore controls how far ahead of TTL the lease renewer re-Logins (default 30s, never
// less than 5s). Set to 0 to disable renewal entirely (useful for static tokens).
func WithRenewBefore(d time.Duration) Option {
	return func(p *Provider) { p.renewBefore = d }
}

func (p *Provider) renewLoop(ctx context.Context, publish func(contracts.Event) bool) {
	var retryDelay time.Duration
	for {
		if ctx.Err() != nil {
			return
		}
		ttl := time.Duration(p.tokenTTL.Load())
		if ttl <= 0 {
			return // non-expiring token; nothing to do
		}
		before := p.renewBefore
		if before < 5*time.Second {
			before = 5 * time.Second
		}
		wait := ttl - before
		if wait < time.Second {
			wait = time.Second
		}
		if retryDelay > 0 {
			wait = retryDelay
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if err := p.loginGate.Acquire(ctx); err != nil {
			return
		}
		token, newTTL, err := p.auth.Login(ctx)
		if err == nil {
			p.mu.Lock()
			p.token = token
			p.mu.Unlock()
			p.tokenTTL.Store(int64(newTTL))
		}
		p.loginGate.Release()
		if err != nil {
			// Retry interval = min(currentTTL/2, 15s) so short-lived dynamic
			// secrets don't blow past expiry while we wait for the next
			// auth.Login round.
			retry := 15 * time.Second
			if half := ttl / 2; half > 0 && half < retry {
				retry = half
			}
			if retry < time.Second {
				retry = time.Second
			}
			retryDelay = retry
			continue
		}
		retryDelay = 0
		publish(contracts.Event{Source: p.name, Reason: "lease-renew", At: time.Now()})
	}
}

// ensureToken returns the exact token to attach to a request. A concurrent
// 403 cannot wipe a token between this check and a separate header read.
func (p *Provider) ensureToken(ctx context.Context) (string, error) {
	if tok := p.loadToken(); tok != "" || p.auth == nil {
		return tok, nil
	}
	if err := p.loginGate.Acquire(ctx); err != nil {
		return "", err
	}
	defer p.loginGate.Release()
	if tok := p.loadToken(); tok != "" {
		return tok, nil
	}
	tok, ttl, err := p.auth.Login(ctx)
	if err != nil {
		return "", support.SafeError("fastconf/vault: auth login failed", err)
	}
	if tok == "" {
		return "", errors.New("fastconf/vault: auth login returned an empty token")
	}
	p.mu.Lock()
	p.token = tok
	p.mu.Unlock()
	p.tokenTTL.Store(int64(ttl))
	return tok, nil
}
