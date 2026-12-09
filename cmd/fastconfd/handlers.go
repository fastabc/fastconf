package main

import (
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/fastabc/fastconf"
)

func (s *server) authorizedRead(r *http.Request) bool {
	if s.readToken == "" {
		return true
	} // embedded callers may opt in explicitly.
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Config-Token")), []byte(s.readToken)) == 1
}

// authorizePlaintext reports whether r asked for unredacted output. It writes 401
// and returns ok=false when the request asks without the unredacted token;
// an empty -unredacted-token disables plaintext output entirely.
func (s *server) authorizePlaintext(w http.ResponseWriter, r *http.Request) (plain, ok bool) {
	if r.URL.Query().Get("unredacted") != "true" {
		return false, true
	}
	if s.unredactedToken == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Unredacted-Token")), []byte(s.unredactedToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false, false
	}
	return true, true
}

func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	if s.mgr.Get() == nil {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok"))
}

// handleVersion needs no token so probes can use it. The free-form reason can
// name file paths or WithReason text, so it requires the read token.
func (s *server) handleVersion(w http.ResponseWriter, r *http.Request) {
	st := s.mgr.Snapshot()
	if st == nil {
		http.Error(w, "no state", http.StatusServiceUnavailable)
		return
	}
	sum := st.Hash()
	cause := st.Cause()
	out := map[string]any{
		"version":    displayVersion,
		"generation": st.Generation(),
		"hash":       hex.EncodeToString(sum[:]),
		"loaded_at":  cause.At,
		"trigger":    cause.Trigger,
	}
	if s.authorizedRead(r) {
		out["reason"] = cause.Reason
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if !s.authorizedRead(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	st := s.mgr.Snapshot()
	if st == nil {
		http.Error(w, "no state", http.StatusServiceUnavailable)
		return
	}
	plain, ok := s.authorizePlaintext(w, r)
	if !ok {
		return
	}
	if path := r.URL.Query().Get("path"); path != "" {
		rawPath := st.RawPath
		if plain {
			rawPath = st.Unredacted().RawPath
		}
		raw, ok, err := rawPath(path)
		if err != nil {
			s.log.LogAttrs(r.Context(), slog.LevelWarn, "fastconfd rawpath failed", slog.String("path", path), slog.Any("err", err))
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return
	}
	view := st.Map
	if plain {
		view = st.Unredacted().Map
	}
	writeJSON(w, http.StatusOK, view())
}

// handleDump returns the current merged state as YAML (default) or JSON
// when the query parameter format=json is set. Secrets are masked unless
// the request passes the unredacted gate.
func (s *server) handleDump(w http.ResponseWriter, r *http.Request) {
	if !s.authorizedRead(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	st := s.mgr.Snapshot()
	if st == nil {
		http.Error(w, "no state", http.StatusServiceUnavailable)
		return
	}
	plain, ok := s.authorizePlaintext(w, r)
	if !ok {
		return
	}
	dump := st.Dump
	if plain {
		dump = st.Unredacted().Dump
	}
	var format fastconf.Format
	var contentType string
	switch r.URL.Query().Get("format") {
	case "", "yaml":
		format, contentType = fastconf.YAML, "application/yaml"
	case "json":
		format, contentType = fastconf.JSON, "application/json"
	case "toml":
		format, contentType = fastconf.TOML, "application/toml"
	default:
		http.Error(w, "unsupported format (want yaml, json, or toml)", http.StatusBadRequest)
		return
	}
	b, err := dump(format)
	if err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelWarn, "fastconfd dump failed", slog.Any("err", err))
		http.Error(w, "dump failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(b)
}

func (s *server) handleReload(w http.ResponseWriter, r *http.Request) {
	if s.reloadToken == "" {
		http.Error(w, "reload authentication is not configured", http.StatusServiceUnavailable)
		return
	}
	got := r.Header.Get("X-Reload-Token")
	// Constant-time compare to avoid a byte-by-byte timing oracle on
	// the reload secret. ConstantTimeCompare returns 0 on length
	// mismatch without examining bytes, which is acceptable for a
	// fixed-length token.
	if subtle.ConstantTimeCompare([]byte(got), []byte(s.reloadToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := s.mgr.Reload(r.Context()); err != nil {
		s.log.LogAttrs(r.Context(), slog.LevelWarn, "fastconfd reload failed", slog.Any("err", err))
		http.Error(w, "reload failed", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write([]byte("reloaded"))
}

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !s.authorizedRead(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	c := s.bus.subscribe()
	defer s.bus.unsubscribe(c)
	// Complete the handshake even when no configuration changes are pending.
	flusher.Flush()
	for {
		select {
		case <-s.stopping:
			return
		case <-r.Context().Done():
			return
		case cause, ok := <-c:
			if !ok {
				return
			}
			payload, _ := json.Marshal(cause)
			if _, err := fmt.Fprintf(w, "event: reload\ndata: %s\n\n", payload); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
