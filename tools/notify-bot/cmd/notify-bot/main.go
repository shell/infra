// Command notify-bot relays Alertmanager and media webhooks to Telegram topics.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/actions"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/alerts"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/logctx"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/media"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/server"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	tgRetryEvery = 30 * time.Second
	// flushEvery also throttles live digest edits: at most one per burst per tick.
	flushEvery = 3 * time.Second
	// reconcileEvery is how often open threads are checked against
	// Alertmanager's alert list (catches resolves muted by a silence).
	reconcileEvery  = 5 * time.Minute
	shutdownTimeout = 10 * time.Second
	httpTimeout     = 10 * time.Second
	// finalFlushTimeout bounds the best-effort digest flush on shutdown.
	finalFlushTimeout = 5 * time.Second
)

func main() {
	configPath := flag.String("config", "/config/config.yml", "path to config.yml")
	healthcheck := flag.Bool("healthcheck", false, "probe -addr /healthz and exit 0 on 200, else 1")
	addr := flag.String("addr", "127.0.0.1:8080", "address probed by -healthcheck")
	flag.Parse()

	if *healthcheck {
		os.Exit(probe(*addr))
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(*configPath); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// probe is the container healthcheck (distroless has no wget/curl). It needs
// no config or secrets.
func probe(addr string) int {
	hc := &http.Client{Timeout: 5 * time.Second}
	resp, err := hc.Get("http://" + addr + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return 1
	}
	return 0
}

func run(configPath string) error {
	slog.Info("starting notify-bot", "version", version)
	cfg, err := config.Load(configPath, os.Getenv)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}

	hc := &http.Client{Timeout: httpTimeout}
	lazy := tg.NewLazy()
	engine := alerts.NewEngine(st, lazy, cfg, logctx.New(cfg, hc), logctx.Link(cfg))
	batcher := media.NewBatcher(st, lazy, cfg)
	am := actions.NewAM(cfg.AlertmanagerURL, hc)
	handler := actions.NewHandler(st, lazy, engine, am, cfg)
	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.New(cfg, st, lazy.Ready, engine, batcher, prometheus.NewRegistry()),
		ReadHeaderTimeout: httpTimeout,
	}

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("http listening", "addr", cfg.Listen)
		if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	var wg sync.WaitGroup
	wg.Go(func() { connect(ctx, cfg, lazy) })
	wg.Go(func() { handler.Run(ctx, lazy.Updates(ctx)) })
	wg.Go(func() { digestLoop(ctx, batcher, lazy) })
	wg.Go(func() { reconcileLoop(ctx, engine, am, lazy) })

	var runErr error
	select {
	case <-sigCtx.Done():
		slog.Info("shutting down")
	case runErr = <-serveErr:
		runErr = fmt.Errorf("http server: %w", runErr)
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutCancel()
	if err := httpSrv.Shutdown(shutCtx); err != nil {
		slog.Error("http shutdown", "err", err)
	}
	cancel() // stops the poller, actions handler, digest and reconcile loops, connect retry
	wg.Wait()
	engine.Wait()
	if lazy.Ready() {
		// Fresh context: Shutdown may have used up shutCtx.
		flushCtx, flushCancel := context.WithTimeout(context.Background(), finalFlushTimeout)
		if err := batcher.Flush(flushCtx); err != nil {
			slog.Warn("final digest flush", "err", err)
		}
		flushCancel()
	}
	if err := st.Close(); err != nil {
		slog.Error("close store", "err", err)
	}
	slog.Info("stopped")
	return runErr
}

// connect creates the real Telegram client, retrying until it succeeds, so a
// bad token or a Telegram outage never crashes the process.
func connect(ctx context.Context, cfg *config.Config, lazy *tg.Lazy) {
	for {
		c, err := tg.New(cfg.BotToken, cfg.ChatID)
		if err == nil {
			lazy.Set(c)
			slog.Info("telegram connected")
			return
		}
		slog.Error("telegram connect failed", "err", err, "retry_in", tgRetryEvery.String())
		t := time.NewTimer(tgRetryEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// digestLoop flushes due media digests at startup and every flushEvery. While
// Telegram is not ready it skips the flush; events stay persisted.
func digestLoop(ctx context.Context, b *media.Batcher, lazy *tg.Lazy) {
	flush := func() {
		if !lazy.Ready() {
			return
		}
		if err := b.Flush(ctx); err != nil {
			slog.Warn("digest flush", "err", err)
		}
	}
	flush()
	t := time.NewTicker(flushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			flush()
		}
	}
}

// reconcileLoop closes threads Alertmanager no longer holds, every
// reconcileEvery. Ticks are skipped until Telegram is ready; an Alertmanager
// error is logged and closes nothing.
func reconcileLoop(ctx context.Context, e *alerts.Engine, am actions.AlertLister, lazy *tg.Lazy) {
	t := time.NewTicker(reconcileEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !lazy.Ready() {
				continue
			}
			if err := e.Reconcile(ctx, am.ActiveFingerprints); err != nil {
				slog.Warn("reconcile skipped", "err", err)
			}
		}
	}
}
