package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/alerts"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/media"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

const secret = "s3cret"

const amBody = `{"version":"4","groupKey":"{}:{alertname=\"X\"}","status":"firing",
"commonLabels":{"alertname":"X","severity":"critical"},
"alerts":[{"status":"firing","fingerprint":"f1","labels":{"alertname":"X","severity":"critical","instance":"h:1"},
"annotations":{"summary":"S"},"startsAt":"2026-12-13T10:00:00Z"}]}`

type harness struct {
	h     http.Handler
	s     *store.Store
	f     *tg.Fake
	e     *alerts.Engine
	ready bool
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	cfg := &config.Config{WebhookSecret: secret, Location: time.UTC, DigestWindow: 3 * time.Minute}
	cfg.ChatID = -1
	cfg.Topics.Alerts, cfg.Topics.Media, cfg.Topics.Reports = 1, 2, 3
	f := tg.NewFake()
	e := alerts.NewEngine(s, f, cfg, nil, nil)
	b := media.NewBatcher(s, f, cfg)
	h := &harness{s: s, f: f, e: e, ready: true}
	h.h = New(cfg, s, func() bool { return h.ready }, e, b, prometheus.NewRegistry())
	return h
}

func (h *harness) do(method, path, body string, auth func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != nil {
		auth(req)
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	return rec
}

func bearer(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }

func testdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "media", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAuthBearerAndBasic(t *testing.T) {
	h := newHarness(t)
	body := testdata(t, "sonarr_grab.json")
	cases := []struct {
		name string
		auth func(*http.Request)
		want int
	}{
		{"none", nil, http.StatusUnauthorized},
		{"bearer", bearer, http.StatusNoContent},
		{"basic", func(r *http.Request) { r.SetBasicAuth("anyone", secret) }, http.StatusNoContent},
		{"wrong bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer nope") }, http.StatusUnauthorized},
		{"wrong basic", func(r *http.Request) { r.SetBasicAuth("anyone", "nope") }, http.StatusUnauthorized},
	}
	for _, c := range cases {
		if rec := h.do("POST", "/hooks/arr", body, c.auth); rec.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, rec.Code, c.want)
		}
	}
	for _, p := range []string{"/healthz", "/metrics"} {
		if rec := h.do("GET", p, "", nil); rec.Code != http.StatusOK {
			t.Errorf("%s without auth: got %d", p, rec.Code)
		}
	}
}

func TestAlertmanagerRouteCallsEngine(t *testing.T) {
	h := newHarness(t)
	rec := h.do("POST", "/alertmanager", amBody, bearer)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	h.e.Wait()
	if len(h.f.Sent) != 1 || h.f.Sent[0].Topic != 1 {
		t.Fatalf("sent: %+v", h.f.Sent)
	}
	th, err := h.s.OpenThread(`{}:{alertname="X"}`)
	if err != nil || th == nil {
		t.Fatalf("thread: %v %v", th, err)
	}
}

func TestArrRouteStartsLiveDigest(t *testing.T) {
	h := newHarness(t)
	rec := h.do("POST", "/hooks/arr", testdata(t, "sonarr_grab.json"), bearer)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	if len(h.f.Sent) != 1 {
		t.Fatalf("first grab should be posted at once as the live digest message, sent: %+v", h.f.Sent)
	}
	p, err := h.s.PendingDigests()
	if err != nil || len(p["Sonarr/Grab"]) != 1 {
		t.Fatalf("pending: %+v %v", p, err)
	}
}

func TestOtherMediaRoutes(t *testing.T) {
	h := newHarness(t)
	for path, file := range map[string]string{"/hooks/bazarr": "bazarr.json", "/hooks/seerr": "seerr_available.json"} {
		if rec := h.do("POST", path, testdata(t, file), bearer); rec.Code != http.StatusNoContent {
			t.Errorf("%s: got %d: %s", path, rec.Code, rec.Body)
		}
	}
}

func TestAppriseSABnzbdRoute(t *testing.T) {
	h := newHarness(t)
	body := `{"title":"SABnzbd: Download Failed","message":"X - Unpacking failed","type":"failure"}`
	if rec := h.do("POST", "/hooks/apprise/sabnzbd", body, bearer); rec.Code != http.StatusNoContent {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	if rec := h.do("POST", "/hooks/apprise/sabnzbd", body, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: got %d", rec.Code)
	}
	if rec := h.do("POST", "/hooks/apprise/unknown", body, bearer); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown app: got %d", rec.Code)
	}
}

func TestEngineErrorIs503(t *testing.T) {
	h := newHarness(t)
	h.f.FailNext = errors.New("telegram down")
	if rec := h.do("POST", "/alertmanager", amBody, bearer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("alertmanager: got %d", rec.Code)
	}
	h.f.FailNext = errors.New("telegram down")
	// Test events are Immediate, so they hit Telegram inside Add.
	if rec := h.do("POST", "/hooks/arr", testdata(t, "arr_test.json"), bearer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("arr: got %d", rec.Code)
	}
}

func TestBadJSONIs400(t *testing.T) {
	h := newHarness(t)
	for _, p := range []string{"/alertmanager", "/hooks/arr", "/hooks/bazarr", "/hooks/seerr", "/hooks/apprise/sabnzbd"} {
		if rec := h.do("POST", p, "{not json", bearer); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d", p, rec.Code)
		}
	}
}

func TestBodyOverLimitIs413(t *testing.T) {
	h := newHarness(t)
	big := `{"x":"` + strings.Repeat("a", maxBody) + `"}`
	if rec := h.do("POST", "/hooks/arr", big, bearer); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestNotReadyIs503AndHealthz503(t *testing.T) {
	h := newHarness(t)
	h.ready = false
	if rec := h.do("POST", "/alertmanager", amBody, bearer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("alertmanager: got %d", rec.Code)
	}
	if len(h.f.Sent) != 0 {
		t.Fatalf("sent while not ready: %+v", h.f.Sent)
	}
	rec := h.do("GET", "/healthz", "", nil)
	if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != "telegram not ready" {
		t.Fatalf("healthz: %d %q", rec.Code, rec.Body)
	}
	if m := h.do("GET", "/metrics", "", nil).Body.String(); !strings.Contains(m, "notifybot_telegram_ready 0") {
		t.Fatalf("metrics missing ready 0:\n%s", m)
	}
}

func TestHealthzDBDown(t *testing.T) {
	h := newHarness(t)
	h.s.Close()
	rec := h.do("GET", "/healthz", "", nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.HasPrefix(rec.Body.String(), "db: ") {
		t.Fatalf("healthz: %d %q", rec.Code, rec.Body)
	}
}

func TestMetricsCountWebhooks(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/hooks/arr", testdata(t, "sonarr_grab.json"), bearer)
	h.do("POST", "/hooks/arr", "{", bearer)
	h.do("POST", "/hooks/arr", "", nil)
	body, _ := io.ReadAll(h.do("GET", "/metrics", "", nil).Body)
	m := string(body)
	for _, want := range []string{
		`notifybot_webhooks_total{code="204",route="arr"} 1`,
		`notifybot_webhooks_total{code="400",route="arr"} 1`,
		`notifybot_webhooks_total{code="401",route="arr"} 1`,
		"notifybot_telegram_ready 1",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics missing %q:\n%s", want, m)
		}
	}
}

func TestMediaPersistsWhileNotReady(t *testing.T) {
	h := newHarness(t)
	h.ready = false
	if rec := h.do("POST", "/hooks/arr", testdata(t, "sonarr_grab.json"), bearer); rec.Code != http.StatusNoContent {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	p, err := h.s.PendingDigests()
	if err != nil || len(p) != 1 || len(p["Sonarr/Grab"]) != 1 {
		t.Fatalf("pending: %+v %v", p, err)
	}
}

func TestImmediateMediaWhileNotReadyIs503(t *testing.T) {
	h := newHarness(t)
	h.ready = false
	if rec := h.do("POST", "/hooks/arr", testdata(t, "arr_test.json"), bearer); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", rec.Code)
	}
	if len(h.f.Sent) != 0 {
		t.Fatalf("sent while not ready: %+v", h.f.Sent)
	}
	if p, _ := h.s.PendingDigests(); len(p) != 0 {
		t.Fatalf("immediate event persisted: %+v", p)
	}
}
