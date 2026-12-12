package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/cmd/internal/cli"
	"github.com/fastabc/fastconf/internal/testutil"
)

func TestListen_ReportsBindFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	other, err := listen(ln.Addr().String())
	if other != nil {
		_ = other.Close()
	}
	if err == nil {
		t.Fatal("occupied listen address was accepted")
	}
}

func newTestServer(t *testing.T) (*server, func()) {
	t.Helper()
	mfs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("a: 1\nnested:\n  k: v\n")},
	}
	bus := newEventBus(defaultMaxSubscribers)
	mgr, err := fastconf.New[map[string]any](context.Background(),
		fastconf.WithFS(mfs),
		fastconf.WithObserver(bus),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return newServer(serverConfig{mgr: mgr, bus: bus}), func() { _ = mgr.Close() }
}

func TestServer_HealthVersionConfig(t *testing.T) {
	s, done := newTestServer(t)
	defer done()
	mux := s.routes()

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("healthz: %d", rr.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/version", nil)
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("version: %d", rr.Code)
	}
	var v map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	if v["version"] != displayVersion || displayVersion == "" {
		t.Fatalf("unexpected binary version: %v", v["version"])
	}
	if _, ok := v["hash"]; !ok {
		t.Fatalf("missing hash: %v", v)
	}
	if got, want := v["loaded_at"], s.mgr.Snapshot().Cause().At.Format(time.RFC3339Nano); got != want {
		t.Fatalf("loaded_at = %v, want %q", got, want)
	}
	if got, want := v["trigger"], string(s.mgr.Snapshot().Cause().Trigger); got != want || want == "" {
		t.Fatalf("trigger = %v, want non-empty %q", got, want)
	}

	req = httptest.NewRequest(http.MethodGet, "/config?path=nested.k", nil)
	rr = httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("config: %d %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "v") {
		t.Fatalf("got %q", rr.Body.String())
	}
}

// /version stays open for probes, but the free-form reason (file paths,
// WithReason text) needs the read token when one is configured.
func TestServer_VersionReasonNeedsReadToken(t *testing.T) {
	s, done := newTestServer(t)
	defer done()
	s.readToken = "read-secret"
	mux := s.routes()
	version := func(token string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/version", nil)
		if token != "" {
			req.Header.Set("X-Config-Token", token)
		}
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("version: %d", rr.Code)
		}
		var v map[string]any
		if err := json.NewDecoder(rr.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, token := range []string{"", "wrong"} {
		v := version(token)
		if _, ok := v["reason"]; ok {
			t.Fatalf("token %q: reason exposed: %v", token, v)
		}
		if v["trigger"] == "" || v["trigger"] == nil {
			t.Fatalf("token %q: trigger missing: %v", token, v)
		}
	}
	if v := version("read-secret"); v["reason"] != s.mgr.Snapshot().Cause().Reason {
		t.Fatalf("authorized reason = %v; want %q", v["reason"], s.mgr.Snapshot().Cause().Reason)
	}
}

func TestServer_ReloadAuth(t *testing.T) {
	s, done := newTestServer(t)
	defer done()
	s.reloadToken = "the-correct-secret"
	mux := s.routes()
	for _, tc := range []struct {
		name, token string
		want        int
	}{
		{"missing", "", http.StatusUnauthorized},
		{"short", "x", http.StatusUnauthorized},
		{"long", "the-correct-secret-extra", http.StatusUnauthorized},
		{"last byte differs", "the-correct-secrey", http.StatusUnauthorized},
		{"all bytes differ", strings.Repeat("x", len(s.reloadToken)), http.StatusUnauthorized},
		{"valid", s.reloadToken, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/reload", nil)
			req.Header.Set("X-Reload-Token", tc.token)
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.want, rr.Body)
			}
		})
	}
}

func TestServer_ReadAuth(t *testing.T) {
	s, done := newTestServer(t)
	defer done()
	s.readToken = "read-secret"
	mux := s.routes()
	for _, path := range []string{"/config", "/dump", "/events"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s without token: got %d", path, rr.Code)
		}
		if path == "/events" {
			continue
		}
		req.Header.Set("X-Config-Token", "read-secret")
		rr = httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s with token: got %d", path, rr.Code)
		}
	}
}

func TestAuthGateRequiresBothTokens(t *testing.T) {
	for _, tc := range []struct {
		name      string
		token     string
		readToken string
		wantErr   bool
	}{
		{"both present", "r", "c", false},
		{"reload token missing", "", "c", true},
		{"read token missing", "r", "", true},
		{"both missing", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := authGate(tc.token, tc.readToken)
			if (err != nil) != tc.wantErr {
				t.Fatalf("authGate(%q, %q) = %v, wantErr %v", tc.token, tc.readToken, err, tc.wantErr)
			}
		})
	}
}

func TestServer_EventsSSE(t *testing.T) {
	s, done := newTestServer(t)
	defer done()
	s.readToken = "read-secret"
	srv := httptest.NewServer(s.routes())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Config-Token", s.readToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE headers must arrive before the first commit: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("content-type: %q", got)
	}
	if err := s.mgr.Reload(ctx, fastconf.WithOverride(map[string]any{"a": 2})); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(resp.Body)
	if !scanner.Scan() || scanner.Text() != "event: reload" {
		t.Fatalf("event line = %q, err = %v", scanner.Text(), scanner.Err())
	}
	if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "data: ") {
		t.Fatalf("data line = %q, err = %v", scanner.Text(), scanner.Err())
	}
	var cause fastconf.ReloadCause
	if err := json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &cause); err != nil {
		t.Fatal(err)
	}
	if cause.Reason != "override" || cause.Trigger != fastconf.TriggerManual || !cause.At.Equal(s.mgr.Snapshot().Cause().At) {
		t.Fatalf("unexpected commit cause: %+v", cause)
	}
	if !scanner.Scan() || scanner.Text() != "" {
		t.Fatalf("missing SSE frame terminator: %q, err = %v", scanner.Text(), scanner.Err())
	}
}

type failingSSEWriter struct {
	header  http.Header
	writes  int
	flushes int
}

func (w *failingSSEWriter) Header() http.Header { return w.header }
func (w *failingSSEWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, io.ErrClosedPipe
}
func (w *failingSSEWriter) WriteHeader(int) {}
func (w *failingSSEWriter) Flush()          { w.flushes++ }

func TestServer_EventsStopsWhenClientWriteFails(t *testing.T) {
	s, done := newTestServer(t)
	defer done()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events", nil)
	w := &failingSSEWriter{header: make(http.Header)}
	finished := make(chan struct{})
	go func() {
		s.handleEvents(w, req)
		close(finished)
	}()

	ready := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s.bus.mu.Lock()
		ready = len(s.bus.subs) == 1
		s.bus.mu.Unlock()
		if ready {
			break
		}
		runtime.Gosched()
	}
	if !ready {
		t.Fatal("SSE handler did not subscribe")
	}
	s.bus.publish(fastconf.ReloadCause{})

	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("SSE handler did not stop after a client write failure")
	}
	if w.writes != 1 || w.flushes != 1 {
		t.Fatalf("writes=%d flushes=%d, want one failed write and only the initial header flush", w.writes, w.flushes)
	}
}

// TestServer_ConfigRedactsByDefault verifies: /config and /dump mask
// secrets unless the request asks for ?unredacted=true and carries the
// separate unredacted token.
func TestServer_ConfigRedactsByDefault(t *testing.T) {
	mfs := fstest.MapFS{
		"conf.d/base/00.yaml": &fstest.MapFile{Data: []byte("db:\n  host: h\n  password: hunter2\n")},
	}
	mgr, err := fastconf.New[map[string]any](context.Background(),
		fastconf.WithFS(mfs), fastconf.WithSecretPaths(cli.DefaultSecretPaths...))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	s := newServer(serverConfig{mgr: mgr, bus: newEventBus(defaultMaxSubscribers)})
	s.unredactedToken = "plain-secret"
	mux := s.routes()
	get := func(target, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if token != "" {
			req.Header.Set("X-Unredacted-Token", token)
		}
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr
	}
	for _, target := range []string{"/config", "/config?path=db", "/dump", "/dump?format=json"} {
		t.Run(target, func(t *testing.T) {
			for _, token := range []string{"", "plain-secret"} {
				rr := get(target, token)
				if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "hunter2") || !strings.Contains(rr.Body.String(), "REDACTED") {
					t.Fatalf("default: %d %s; want 200 with masked secret", rr.Code, rr.Body)
				}
			}
			sep := "?"
			if strings.Contains(target, "?") {
				sep = "&"
			}
			plainTarget := target + sep + "unredacted=true"
			for _, token := range []string{"", "wrong"} {
				if rr := get(plainTarget, token); rr.Code != http.StatusUnauthorized {
					t.Fatalf("unredacted with token %q: %d; want 401", token, rr.Code)
				}
			}
			if rr := get(plainTarget, "plain-secret"); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "hunter2") {
				t.Fatalf("unredacted with token: %d %s; want plaintext", rr.Code, rr.Body)
			}
		})
	}
}

func TestServer_ReloadErrorNotEchoed(t *testing.T) {
	p := testutil.NewFakeProvider("test", 0, map[string]any{"a": 1})
	mgr, err := fastconf.New[map[string]any](context.Background(), fastconf.WithProvider(p))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	p.LoadErr = errors.New("dial tcp 10.0.0.9:8500")
	var logs bytes.Buffer
	s := newServer(serverConfig{mgr: mgr, bus: newEventBus(defaultMaxSubscribers), reloadToken: "reload-secret", log: slog.New(slog.NewTextHandler(&logs, nil))})
	req := httptest.NewRequest(http.MethodPost, "/reload", nil)
	req.Header.Set("X-Reload-Token", "reload-secret")
	rr := httptest.NewRecorder()
	s.routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusInternalServerError || rr.Body.String() != "reload failed\n" {
		t.Fatalf("response = %d %q", rr.Code, rr.Body.String())
	}
	if !strings.Contains(logs.String(), "10.0.0.9:8500") {
		t.Fatalf("missing error detail in logs: %s", logs.String())
	}
}

type failingDumpValue struct{}

func (failingDumpValue) MarshalJSON() ([]byte, error) {
	return nil, errors.New("internal /private/config.yaml")
}
func (failingDumpValue) MarshalYAML() (any, error) {
	return nil, errors.New("internal /private/config.yaml")
}

func TestServer_DumpErrorNotEchoed(t *testing.T) {
	mgr, err := fastconf.New[map[string]any](context.Background(),
		fastconf.WithProvider(testutil.NewFakeProvider("test", 0, map[string]any{"password": "pw"})),
		fastconf.WithSecretPaths("password"),
		fastconf.WithRedactor(func(string, any) any { return failingDumpValue{} }),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			var logs bytes.Buffer
			s := newServer(serverConfig{mgr: mgr, bus: newEventBus(defaultMaxSubscribers), log: slog.New(slog.NewTextHandler(&logs, nil))})
			req := httptest.NewRequest(http.MethodGet, "/dump?format="+format, nil)
			rr := httptest.NewRecorder()
			s.routes().ServeHTTP(rr, req)
			if rr.Code != http.StatusInternalServerError || rr.Body.String() != "dump failed\n" {
				t.Fatalf("response = %d %q", rr.Code, rr.Body.String())
			}
			if !strings.Contains(logs.String(), "/private/config.yaml") {
				t.Fatalf("missing detail: %s", logs.String())
			}
		})
	}
}

func TestParseFlags_TokensNeverPrinted(t *testing.T) {
	env := map[string]string{"FASTCONFD_RELOAD_TOKEN": "reload-secret", "FASTCONFD_READ_TOKEN": "read-secret", "FASTCONFD_UNREDACTED_TOKEN": "plain-secret"}
	getenv := func(k string) string { return env[k] }
	for _, args := range [][]string{{"-bogus"}, {"-h"}} {
		var stderr bytes.Buffer
		if _, err := parseFlags(args, getenv, &stderr); err == nil {
			t.Fatal("want parse error")
		}
		for _, v := range env {
			if strings.Contains(stderr.String(), v) {
				t.Fatalf("usage leaked %q", v)
			}
		}
	}
	f, err := parseFlags(nil, getenv, io.Discard)
	if err != nil || f.reloadToken != "reload-secret" || f.readToken != "read-secret" || f.unredactedToken != "plain-secret" {
		t.Fatalf("fallback failed: %v", err)
	}
	f, err = parseFlags([]string{"-reload-token", "flag-wins", "-read-token", "read-wins", "-unredacted-token", "plain-wins"}, getenv, io.Discard)
	if err != nil || f.reloadToken != "flag-wins" || f.readToken != "read-wins" || f.unredactedToken != "plain-wins" {
		t.Fatalf("flag precedence failed: %v", err)
	}
}

func TestServer_ShutdownEndsIdleEventStream(t *testing.T) {
	s, done := newTestServer(t)
	defer done()
	testServer := httptest.NewUnstartedServer(nil)
	testServer.Config = s.httpServer("")
	testServer.Start()
	defer testServer.Close()
	resp, err := testServer.Client().Get(testServer.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := testServer.Config.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown with idle SSE client: %v", err)
	}
	if body, err := io.ReadAll(resp.Body); err != nil || len(body) != 0 {
		t.Fatalf("stream ended with %q, %v", body, err)
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineRecorder) SetWriteDeadline(at time.Time) error {
	w.deadlines = append(w.deadlines, at)
	return nil
}

func TestServer_EventsKeepalive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(serverConfig{bus: newEventBus(defaultMaxSubscribers)})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/events", nil)
		rr := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.routes().ServeHTTP(rr, req)
		}()
		synctest.Wait()
		time.Sleep(25 * time.Second)
		synctest.Wait()
		s.stopStreams()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("directly mounted stream did not stop")
		}
		if !rr.Flushed || rr.Body.String() != ": keepalive\n\n" {
			t.Fatalf("heartbeat = %q", rr.Body)
		}
		want := []time.Time{start.Add(15 * time.Second), {}, start.Add(40 * time.Second), {}}
		if len(rr.deadlines) != len(want) {
			t.Fatalf("write deadlines: %v", rr.deadlines)
		}
		for i, deadline := range rr.deadlines {
			if !deadline.Equal(want[i]) {
				t.Fatalf("deadline[%d]=%v, want %v", i, deadline, want[i])
			}
		}
	})
}

func TestServer_DeadlinesAndLifecycle(t *testing.T) {
	s := newServer(serverConfig{bus: newEventBus(defaultMaxSubscribers)})
	stop := s.stopping
	if stop == nil {
		t.Error("routes have no shutdown signal")
	}
	srv := s.httpServer("")
	if srv.WriteTimeout != 15*time.Second {
		t.Errorf("write timeout = %v", srv.WriteTimeout)
	}
	if s.stopping != stop {
		t.Error("httpServer replaced the existing shutdown signal")
	}
	if err := srv.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestServer_ReloadBodyBudget(t *testing.T) {
	s, closeManager := newTestServer(t)
	defer closeManager()
	s.reloadToken = "reload"
	for _, tc := range []struct {
		name    string
		size    int
		unknown bool
		want    int
	}{
		{"limit", 4096, false, 200}, {"too large", 4097, false, 413}, {"unknown length", 4097, true, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/reload", strings.NewReader(strings.Repeat(" ", tc.size)))
			if tc.unknown {
				req.ContentLength = -1
			}
			req.Header.Set("X-Reload-Token", s.reloadToken)
			rr := httptest.NewRecorder()
			s.routes().ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status=%d, want %d", rr.Code, tc.want)
			}
		})
	}
}

func TestParseFlags_MaxSSEClients(t *testing.T) {
	for _, value := range []string{"0", "-1", "1"} {
		_, err := parseFlags([]string{"-max-sse-clients", value}, func(string) string { return "" }, io.Discard)
		if (err == nil) != (value == "1") {
			t.Errorf("limit %q: %v", value, err)
		}
	}
}

func TestServer_EventsSubscriberLimit(t *testing.T) {
	bus := newEventBus(1)
	s := newServer(serverConfig{bus: bus, readToken: "fixture"})
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = s.httpServer("")
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	open := func(token string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Config-Token", token)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			_ = resp.Body.Close()
			t.Fatalf("status %d, want %d", resp.StatusCode, want)
		}
		return resp
	}
	first := open(s.readToken, http.StatusOK)
	defer func() { _ = first.Body.Close() }()
	_ = open("", http.StatusUnauthorized).Body.Close()
	excess := open(s.readToken, http.StatusServiceUnavailable)
	_ = excess.Body.Close()
	if excess.Header.Get("Retry-After") != "5" || excess.Header.Get("Content-Type") == "text/event-stream" {
		t.Fatalf("over-capacity response headers: %v", excess.Header)
	}
	_ = first.Body.Close()
	testutil.WaitFor(t, func() bool {
		bus.mu.Lock()
		defer bus.mu.Unlock()
		return len(bus.subs) == 0
	}, time.Second, "SSE slot released")
	_ = open(s.readToken, http.StatusOK).Body.Close()
}
