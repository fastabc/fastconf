package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fastabc/fastconf/codec"
	"github.com/fastabc/fastconf/contracts"
	httpprov "github.com/fastabc/fastconf/providers/http"
)

type yamlCodec struct{}

// Decode is a no-frills YAML codec for tests; we re-use the framework's
// public yaml codec by importing through a tiny adapter to avoid pulling
// a YAML library into this package's test surface.
func (yamlCodec) Decode(data []byte) (map[string]any, error) {
	// Tiny "key: value" line parser is enough for these tests.
	out := map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		i := strings.Index(line, ":")
		if i < 0 {
			return nil, errors.New("bad line: " + line)
		}
		out[strings.TrimSpace(line[:i])] = strings.TrimSpace(line[i+1:])
	}
	return out, nil
}

func TestProvider_LoadRechecksChangedContentType(t *testing.T) {
	var changed atomic.Bool
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		contentType := "application/yaml"
		if changed.Load() {
			contentType = "application/json"
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, `{"value": 01}`) // YAML accepts this; JSON does not.
	}))
	defer srv.Close()
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprint(explicit), func(t *testing.T) {
			changed.Store(false)
			var dec contracts.Decoder
			if explicit {
				dec, _ = codec.For("yaml")
			}
			p, err := httpprov.New("test", srv.URL, dec)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Load(context.Background()); err != nil {
				t.Fatal(err)
			}
			changed.Store(true)
			for range 2 {
				_, err := p.Load(context.Background())
				if (err != nil) == explicit {
					t.Fatalf("explicit=%v: changed content type load = %v", explicit, err)
				}
			}
		})
	}
}

func TestNew_Validation(t *testing.T) {
	if _, err := httpprov.New("", "http://x", yamlCodec{}); err == nil {
		t.Error("expected error on empty name")
	}
	if _, err := httpprov.New("n", "", yamlCodec{}); err == nil {
		t.Error("expected error on empty url")
	}
	if _, err := httpprov.New("n", "http://x", nil); err != nil {
		t.Error("nil codec should select by Content-Type:", err)
	}
}

func TestProvider_LoadAndETagShortCircuit(t *testing.T) {
	calls := atomic.Int32{}
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		calls.Add(1)
		const etag = `"v1"`
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(nethttp.StatusNotModified)
			w.Header().Set("ETag", etag)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = io.WriteString(w, "key: hello")
	}))
	defer srv.Close()

	p, err := httpprov.New("test", srv.URL, yamlCodec{})
	if err != nil {
		t.Fatal(err)
	}
	outSnapshot, err := p.Load(context.Background())
	out := outSnapshot.Map
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if out["key"] != "hello" {
		t.Errorf("decoded: %v", out)
	}
	// Second load should re-use cached body when server returns 304.
	out2Snapshot, err := p.Load(context.Background())
	out2 := out2Snapshot.Map
	if err != nil {
		t.Fatalf("Load #2: %v", err)
	}
	if out2["key"] != "hello" {
		t.Errorf("304 fallthrough lost data: %v", out2)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("expected 2 server hits, got %d", got)
	}
}

func TestProvider_WatchEmitsOnDiff(t *testing.T) {
	current := atomic.Pointer[string]{}
	v1 := "key: a"
	current.Store(&v1)
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		_, _ = io.WriteString(w, *current.Load())
	}))
	defer srv.Close()

	p, err := httpprov.New("watch", srv.URL, yamlCodec{}, httpprov.WithInterval(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := p.Watch(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	// Mutate the response; expect at least one event.
	v2 := "key: b"
	current.Store(&v2)
	select {
	case ev := <-ch:
		if ev.Source != "watch" || ev.Reason != "http-poll-diff" {
			t.Errorf("source: %v", ev.Source)
		}
	case <-ctx.Done():
		t.Fatal("no event received")
	}

	// Implements the contracts.Provider interface.
	var _ contracts.Provider = p
}

func TestProvider_RejectsOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		_, _ = io.WriteString(w, "key: too-large")
	}))
	defer srv.Close()
	p, err := httpprov.New("limited", srv.URL, yamlCodec{}, httpprov.WithMaxBodyBytes(4))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); !errors.Is(err, contracts.ErrTooLarge) {
		t.Fatalf("Load error = %v, want ErrTooLarge", err)
	}
}

func TestContentTypeAndManualReload(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		hits++
		if r.Header.Get("If-None-Match") == "rev1" {
			w.WriteHeader(nethttp.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("ETag", "rev1")
		_, _ = w.Write([]byte(`{"port":8080}`))
	}))
	defer srv.Close()
	p, err := httpprov.New("remote", srv.URL, nil, httpprov.WithInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		snap, err := p.Load(context.Background())
		if err != nil || snap.Map["port"] != json.Number("8080") || snap.Revision != "rev1" {
			t.Fatalf("Load = %#v, %v", snap, err)
		}
	}
	ch, err := p.Watch(context.Background(), "")
	if err != nil || ch != nil || hits != 2 {
		t.Fatalf("Watch = %v, %v; hits=%d", ch, err, hits)
	}
}

type revisionDecoder string

func (d revisionDecoder) Decode([]byte) (map[string]any, error) {
	return map[string]any{"revision": string(d)}, nil
}

func TestProvider_RegistryInvalidatesAcceptedDocument(t *testing.T) {
	for _, tag := range []string{"", `"v1"`} {
		t.Run("etag="+tag, func(t *testing.T) {
			const name = "fastconf-http-revision-test"
			codec.RegisterExt(name, name)
			codec.Register(name, revisionDecoder("first"))
			srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
				if tag != "" && r.Header.Get("If-None-Match") == tag {
					w.WriteHeader(nethttp.StatusNotModified)
					return
				}
				w.Header().Set("Content-Type", "application/"+name)
				w.Header().Set("ETag", tag)
				_, _ = io.WriteString(w, "unchanged")
			}))
			defer srv.Close()
			p, err := httpprov.New("cache", srv.URL, nil, httpprov.WithInterval(time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			check := func(want string) {
				t.Helper()
				snap, err := p.Load(t.Context())
				if err != nil || snap.Map["revision"] != want {
					t.Fatalf("load=%v err=%v want=%s", snap, err, want)
				}
			}
			check("first")
			codec.Register(name, revisionDecoder("second"))
			check("second")
			codec.Register(name+"-alias", revisionDecoder("third"))
			check("second")
			codec.RegisterExt(name, name+"-alias")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			events, err := p.Watch(ctx, "")
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-events:
			case <-time.After(time.Second):
				t.Fatal("watch missed registry remapping")
			}
			check("third")
		})
	}
}

func TestHTTPProvider_DoesNotFollowRedirectWithHeaders(t *testing.T) {
	var reached atomic.Int32
	target := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		reached.Add(1)
		_, _ = w.Write([]byte("k: stolen"))
	}))
	defer target.Close()
	origin := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		if r.Header.Get("X-Api-Key") != "private" {
			t.Error("initial request lost header")
		}
		nethttp.Redirect(w, r, target.URL, nethttp.StatusFound)
	}))
	defer origin.Close()
	p, err := httpprov.New("redirect", origin.URL, yamlCodec{}, httpprov.WithHeader("X-Api-Key", "private"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Load(context.Background()); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("want rejected 302, got %v", err)
	}
	if reached.Load() != 0 {
		t.Fatal("redirect target received a request")
	}
}

type errorResponse struct {
	*strings.Reader
	closed bool
}

func (r *errorResponse) Close() error { r.closed = true; return nil }
func (r *errorResponse) Do(*nethttp.Request) (*nethttp.Response, error) {
	return &nethttp.Response{StatusCode: 503, Body: r}, nil
}

func TestProviderBoundedErrorDrain(t *testing.T) {
	for _, size := range []int{7, 8192} {
		body := &errorResponse{Reader: strings.NewReader(strings.Repeat("a", size))}
		p, err := httpprov.New("fixture", "https://config.invalid", nil, httpprov.WithClient(body))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Load(t.Context()); err == nil || !strings.Contains(err.Error(), "503") {
			t.Fatalf("missing status: %v", err)
		}
		if !body.closed || body.Len() != max(0, size-4096) {
			t.Fatalf("size=%d closed=%v unread=%d", size, body.closed, body.Len())
		}
	}
}
