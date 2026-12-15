// Package server exposes notify-bot's inbound webhooks, health check and
// metrics over HTTP.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/alerts"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/media"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
)

// maxBody caps every webhook request body (1 MiB).
const maxBody = 1 << 20

const pingTimeout = 2 * time.Second

// appriseApps maps /hooks/apprise/<slug> to the app name shown in messages.
var appriseApps = map[string]string{"sabnzbd": "SABnzbd"}

type server struct {
	secret   []byte
	store    *store.Store
	ready    func() bool
	engine   *alerts.Engine
	batcher  *media.Batcher
	webhooks *prometheus.CounterVec
}

// New returns the HTTP handler. ready reports whether Telegram is usable;
// webhooks are refused with 503 until it is, so senders retry.
func New(cfg *config.Config, s *store.Store, ready func() bool, e *alerts.Engine, b *media.Batcher, reg *prometheus.Registry) http.Handler {
	srv := &server{
		secret:  []byte(cfg.WebhookSecret),
		store:   s,
		ready:   ready,
		engine:  e,
		batcher: b,
		webhooks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "notifybot_webhooks_total",
			Help: "Inbound webhook requests by route and HTTP status code.",
		}, []string{"route", "code"}),
	}
	reg.MustRegister(srv.webhooks, prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "notifybot_telegram_ready",
		Help: "1 if the Telegram client is connected, else 0.",
	}, func() float64 {
		if ready() {
			return 1
		}
		return 0
	}))

	mux := http.NewServeMux()
	// Only Alertmanager retries, so only it is refused before reading the body
	// while Telegram is not ready; media senders never retry, so their events
	// are persisted whenever possible (see media).
	mux.Handle("POST /alertmanager", srv.webhook("alertmanager", true, srv.alertmanager))
	mux.Handle("POST /hooks/arr", srv.webhook("arr", false, srv.media(media.ParseArr)))
	mux.Handle("POST /hooks/bazarr", srv.webhook("bazarr", false, srv.media(media.ParseBazarr)))
	mux.Handle("POST /hooks/seerr", srv.webhook("seerr", false, srv.media(media.ParseSeerr)))
	// Apprise json:// senders, one fixed route per app (bounded metric labels).
	for slug, app := range appriseApps {
		mux.Handle("POST /hooks/apprise/"+slug, srv.webhook("apprise_"+slug, false,
			srv.media(func(b []byte) (media.Event, error) { return media.ParseApprise(app, b) })))
	}
	mux.HandleFunc("GET /healthz", srv.healthz)
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return mux
}

// webhook wraps a body handler with metrics, auth, the body limit and, if
// gateReady, the readiness gate. fn returns the status code to send; errors
// are logged here.
func (s *server) webhook(route string, gateReady bool, fn func(ctx context.Context, body []byte) (int, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code, err := s.serve(w, r, gateReady, fn)
		if err != nil {
			slog.Error("webhook failed", "route", route, "code", code, "err", err)
		}
		s.webhooks.WithLabelValues(route, strconv.Itoa(code)).Inc()
		if code == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="notify-bot"`)
		}
		if code < 300 {
			w.WriteHeader(code)
			return
		}
		http.Error(w, http.StatusText(code), code)
	})
}

func (s *server) serve(w http.ResponseWriter, r *http.Request, gateReady bool, fn func(context.Context, []byte) (int, error)) (int, error) {
	if !s.authorized(r) {
		return http.StatusUnauthorized, nil
	}
	if gateReady && !s.ready() {
		return http.StatusServiceUnavailable, nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return http.StatusRequestEntityTooLarge, err
		}
		return http.StatusBadRequest, err
	}
	return fn(r.Context(), body)
}

func (s *server) authorized(r *http.Request) bool {
	var got string
	if _, pass, ok := r.BasicAuth(); ok { // any username is accepted
		got = pass
	} else if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		got = strings.TrimPrefix(h, "Bearer ")
	} else {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), s.secret) == 1
}

func (s *server) alertmanager(ctx context.Context, body []byte) (int, error) {
	var p alerts.Payload
	if err := json.Unmarshal(body, &p); err != nil {
		return http.StatusBadRequest, fmt.Errorf("decode payload: %w", err)
	}
	if err := s.engine.Handle(ctx, p); err != nil {
		return http.StatusServiceUnavailable, err
	}
	return http.StatusOK, nil
}

// media parses a media webhook. Non-immediate events are only persisted by
// Add, so they are accepted even while Telegram is not ready; immediate ones
// need Telegram and get 503 then.
func (s *server) media(parse func([]byte) (media.Event, error)) func(context.Context, []byte) (int, error) {
	return func(ctx context.Context, body []byte) (int, error) {
		e, err := parse(body)
		if err != nil {
			return http.StatusBadRequest, err
		}
		if e.Immediate && !s.ready() {
			return http.StatusServiceUnavailable, nil
		}
		if err := s.batcher.Add(ctx, e); err != nil {
			return http.StatusServiceUnavailable, err
		}
		return http.StatusNoContent, nil
	}
}

// healthz is 200 only if the DB answers and Telegram is ready; otherwise 503
// with a one-line reason.
func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		http.Error(w, "db: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	if !s.ready() {
		http.Error(w, "telegram not ready", http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}
