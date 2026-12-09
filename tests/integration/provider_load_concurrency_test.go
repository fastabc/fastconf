package integration_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastabc/fastconf/contracts"
	"github.com/fastabc/fastconf/providers/consul"
	fchttp "github.com/fastabc/fastconf/providers/http"
	"github.com/fastabc/fastconf/providers/vault"
)

type loadTestTransport func(*http.Request) (*http.Response, error)

func (f loadTestTransport) Do(r *http.Request) (*http.Response, error) { return f(r) }

type observedLoadContext struct {
	context.Context
	observed chan struct{}
	once     sync.Once
}

func (c *observedLoadContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.observed) })
	return c.Context.Done()
}

func TestConcurrentProviderLoadsCanCancelBeforeReading(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(loadTestTransport) (contracts.Provider, error)
	}{
		{"http", func(client loadTestTransport) (contracts.Provider, error) {
			return fchttp.New("test", "https://config.example", nil, fchttp.WithClient(client))
		}},
		{"consul", func(client loadTestTransport) (contracts.Provider, error) {
			return consul.New("https://config.example", "test", consul.WithClient(client))
		}},
		{"vault", func(client loadTestTransport) (contracts.Provider, error) {
			return vault.New("https://config.example", "test", "test-token", vault.WithClient(client))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			started, release, unexpected := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			var fetches atomic.Int32
			p, err := tc.build(func(req *http.Request) (*http.Response, error) {
				n := fetches.Add(1)
				if n == 1 {
					close(started)
					select {
					case <-release:
					case <-req.Context().Done():
						return nil, req.Context().Err()
					}
				} else {
					select {
					case <-release:
					default:
						unexpected <- struct{}{}
						return nil, errors.New("unexpected overlapping read")
					}
					if tc.name == "http" && req.Header.Get("If-None-Match") != strconv.Quote("1") {
						return nil, errors.New("queued load did not use the accepted ETag")
					}
				}
				rev := strconv.Itoa(int(n))
				var body string
				h := http.Header{}
				switch tc.name {
				case "http":
					h.Set("Content-Type", "application/json")
					h.Set("ETag", strconv.Quote(rev))
					body = fmt.Sprintf(`{"value":%q}`, rev)
				case "consul":
					h.Set("X-Consul-Index", rev)
					body = fmt.Sprintf(`[{"Key":"test/value","Value":%q}]`, base64.StdEncoding.EncodeToString([]byte(rev)))
				case "vault":
					body = fmt.Sprintf(`{"data":{"data":{"value":%q},"metadata":{"version":%s}}}`, rev, rev)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			first := make(chan error, 1)
			go func() {
				s, err := p.Load(ctx)
				if err == nil && s.Map["value"] != "1" {
					err = fmt.Errorf("first snapshot = %v", s.Map)
				}
				first <- err
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("first transport call never started")
			}
			secondCtx, cancelSecond := context.WithCancel(ctx)
			defer cancelSecond()
			observed := &observedLoadContext{Context: secondCtx, observed: make(chan struct{})}
			second := make(chan error, 1)
			go func() { _, err := p.Load(observed); second <- err }()
			select {
			case <-observed.observed:
			case <-unexpected:
				t.Fatal("second Load reached transport before first accepted its result")
			case <-ctx.Done():
				t.Fatal("second Load did not reach its cancellation boundary")
			}
			cancelSecond()
			if err := await(t, second); !errors.Is(err, context.Canceled) || fetches.Load() != 1 {
				t.Fatalf("waiting Load: err=%v fetches=%d", err, fetches.Load())
			}
			unblock()
			if err := await(t, first); err != nil {
				t.Fatal(err)
			}
			s, err := p.Load(ctx)
			if err != nil || s.Map["value"] != "2" || strings.Trim(s.Revision, `"`) != "2" {
				t.Fatalf("following Load: snapshot=%+v err=%v", s, err)
			}
		})
	}
}
