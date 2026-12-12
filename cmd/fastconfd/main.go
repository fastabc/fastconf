// Command fastconfd serves configuration snapshots through authenticated HTTP and SSE.
// See docs/cookbook/deployment/sidecar.md for endpoints, tokens and deployment.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/cmd/internal/cli"
)

// Set by the distribution build with -X main.version=<tag>.
var version string

var displayVersion = func() string {
	if version != "" {
		return version
	}
	return fastconf.Version()
}()

func main() {
	f, err := parseFlags(os.Args[1:], os.Getenv, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		os.Exit(2)
	}
	if f.showVersion {
		fmt.Printf("fastconfd %s\n", displayVersion)
		return
	}
	flags := f.cli

	if err := authGate(f.reloadToken, f.readToken); err != nil {
		fmt.Fprintln(os.Stderr, "fastconfd: "+err.Error())
		os.Exit(2)
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ln, err := listen(f.addr)
	if err != nil {
		log.LogAttrs(context.Background(), slog.LevelError, "listen failed", slog.Any("err", err))
		os.Exit(1)
	}
	defer func() { _ = ln.Close() }()

	bus := newEventBus(f.maxSSEClients)
	mgr, err := cli.NewManager[map[string]any](ctx, flags,
		fastconf.WithWatch(fastconf.Watch{}),
		fastconf.WithLogger(log),
		fastconf.WithObserver(bus),
		fastconf.WithSecretPaths(f.secretPaths...),
	)
	if err != nil {
		log.LogAttrs(context.Background(), slog.LevelError, "initial reload failed", slog.Any("err", err))
		os.Exit(1)
	}
	defer func() { _ = mgr.Close() }()

	srv := newServer(serverConfig{
		mgr:             mgr,
		bus:             bus,
		reloadToken:     f.reloadToken,
		readToken:       f.readToken,
		unredactedToken: f.unredactedToken,
		log:             log,
	})
	httpSrv := srv.httpServer(f.addr)
	go func() {
		log.LogAttrs(context.Background(), slog.LevelInfo, "fastconfd listening", slog.String("addr", f.addr))
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.LogAttrs(context.Background(), slog.LevelError, "http serve", slog.Any("err", err))
			cancel()
		}
	}()

	<-ctx.Done()
	log.LogAttrs(context.Background(), slog.LevelInfo, "fastconfd shutting down")
	shutdownCtx, c := context.WithTimeout(context.Background(), 5*time.Second)
	defer c()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.LogAttrs(context.Background(), slog.LevelWarn, "http shutdown", slog.Any("err", err))
		_ = httpSrv.Close()
	}
}

func listen(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }

// authGate requires read and reload tokens even on loopback: other host/pod
// processes can reach it, and diagnostic endpoints expose the merged configuration.
func authGate(reloadToken, readToken string) error {
	if reloadToken == "" || readToken == "" {
		return errors.New("-reload-token and -read-token are required")
	}
	return nil
}

type daemonFlags struct {
	cli                                           cli.Flags
	maxSSEClients                                 int
	addr, reloadToken, readToken, unredactedToken string
	secretPaths                                   []string
	showVersion                                   bool
}

func parseFlags(args []string, getenv func(string) string, stderr io.Writer) (daemonFlags, error) {
	var f daemonFlags
	fs := flag.NewFlagSet("fastconfd", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cli.RegisterLoadFlags(fs, &f.cli)
	fs.BoolVar(&f.showVersion, "version", false, "print version and exit")
	fs.IntVar(&f.maxSSEClients, "max-sse-clients", defaultMaxSubscribers, "maximum concurrent /events subscribers (positive)")
	fs.StringVar(&f.addr, "addr", "127.0.0.1:8650", "HTTP listen address")
	fs.StringVar(&f.reloadToken, "reload-token", "", "shared secret for POST /reload (default $FASTCONFD_RELOAD_TOKEN)")
	fs.StringVar(&f.readToken, "read-token", "", "shared secret for config, dump and events (default $FASTCONFD_READ_TOKEN)")
	fs.StringVar(&f.unredactedToken, "unredacted-token", "", "shared secret for plaintext (default $FASTCONFD_UNREDACTED_TOKEN; empty disables plaintext)")
	fs.Func("secret-path", "dotted path pattern to redact (repeatable; * = one segment, ** = any)", func(v string) error { f.secretPaths = append(f.secretPaths, v); return nil })
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	if f.maxSSEClients <= 0 {
		err := errors.New("-max-sse-clients must be positive")
		_, _ = fmt.Fprintln(stderr, "fastconfd:", err)
		return f, err
	}
	if f.reloadToken == "" {
		f.reloadToken = getenv("FASTCONFD_RELOAD_TOKEN")
	}
	if f.readToken == "" {
		f.readToken = getenv("FASTCONFD_READ_TOKEN")
	}
	if f.unredactedToken == "" {
		f.unredactedToken = getenv("FASTCONFD_UNREDACTED_TOKEN")
	}
	return f, nil
}
