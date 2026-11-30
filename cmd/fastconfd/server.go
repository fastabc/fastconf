package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/fastabc/fastconf"
)

type serverConfig struct {
	mgr             *fastconf.Manager[map[string]any]
	bus             *eventBus
	reloadToken     string
	readToken       string
	unredactedToken string
	log             *slog.Logger
}

type server struct {
	mgr             *fastconf.Manager[map[string]any]
	bus             *eventBus
	reloadToken     string
	readToken       string
	stopping        <-chan struct{}
	unredactedToken string
	log             *slog.Logger
}

func newServer(cfg serverConfig) *server {
	log := cfg.log
	if log == nil {
		log = slog.Default()
	}
	return &server{
		mgr:             cfg.mgr,
		bus:             cfg.bus,
		reloadToken:     cfg.reloadToken,
		readToken:       cfg.readToken,
		unredactedToken: cfg.unredactedToken,
		log:             log,
	}
}

func (s *server) httpServer(addr string) *http.Server {
	streams, stopStreams := context.WithCancel(context.Background())
	s.stopping = streams.Done()
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	srv.RegisterOnShutdown(stopStreams)
	return srv
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /version", s.handleVersion)
	mux.HandleFunc("GET /config", s.handleConfig)
	mux.HandleFunc("GET /dump", s.handleDump)
	mux.HandleFunc("POST /reload", s.handleReload)
	mux.HandleFunc("GET /events", s.handleEvents)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
