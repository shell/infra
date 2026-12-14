package alerts

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

const alertsTopic = 7

type harness struct {
	e     *Engine
	s     *store.Store
	f     *tg.Fake
	clock time.Time
}

func newHarness(t *testing.T, ctxFn ContextFunc, linkFn LinkFunc) *harness {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	cfg := &config.Config{Location: nyc, HostsByIP: hosts}
	cfg.Topics.Alerts = alertsTopic
	f := tg.NewFake()
	h := &harness{s: s, f: f, clock: t0.Add(5 * time.Minute)}
	h.e = NewEngine(s, f, cfg, ctxFn, linkFn)
	h.e.now = func() time.Time { return h.clock }
	return h
}

func (h *harness) handle(t *testing.T, p Payload) {
	t.Helper()
	if err := h.e.Handle(context.Background(), p); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	h.e.Wait()
}

func pAlert(fp, status string) Alert {
	a := Alert{
		Status:      status,
		Fingerprint: fp,
		Labels: map[string]string{
			"alertname": "PrometheusTargetMissing", "severity": "critical",
			"instance": "192.168.10." + fp + ":8888",
		},
		Annotations: map[string]string{"summary": "Scrape target down", "description": "down " + fp},
		StartsAt:    t0,
	}
	if status == "resolved" {
		a.EndsAt = t0.Add(time.Hour)
	}
	return a
}

func payload(as ...Alert) Payload {
	return Payload{
		Version: "4", GroupKey: `{}:{alertname="PrometheusTargetMissing"}`, Status: "firing",
		CommonLabels: map[string]string{"alertname": "PrometheusTargetMissing", "severity": "critical"},
		Alerts:       as,
	}
}

func ctxReply(html string) ContextFunc {
	return func(context.Context, *store.Thread) string { return html }
}

func link(url string) LinkFunc {
	return func(*store.Thread) string { return url }
}

func hasAck(kb tg.Keyboard) bool {
	return len(kb) > 0 && len(kb[0]) > 0 && kb[0][0].Data == "ack"
}

func TestNewGroupCreatesRootAndContextReply(t *testing.T) {
	h := newHarness(t, ctxReply("<pre>logs</pre>"), link("https://grafana.example/x"))
	h.handle(t, payload(pAlert("1", "firing")))

	if len(h.f.Sent) != 2 {
		t.Fatalf("sent %d messages: %+v", len(h.f.Sent), h.f.Sent)
	}
	root := h.f.Sent[0]
	if root.Topic != alertsTopic || root.ReplyTo != 0 || !hasAck(root.Keyboard) || !strings.Contains(root.HTML, "Scrape target down") {
		t.Errorf("root: %+v", root)
	}
	if len(root.Keyboard) != 2 || root.Keyboard[1][0].URL != "https://grafana.example/x" {
		t.Errorf("root grafana button: %+v", root.Keyboard)
	}
	if r := h.f.Sent[1]; r.ReplyTo != 1 || r.Topic != alertsTopic || r.HTML != "<pre>logs</pre>" {
		t.Errorf("context reply: %+v", r)
	}
	if len(h.f.Edits) != 0 {
		t.Errorf("async context reply must not edit the root: %+v", h.f.Edits)
	}
	th, err := h.s.OpenThread(payload().GroupKey)
	if err != nil || th == nil {
		t.Fatalf("thread: %v %v", th, err)
	}
	if th.RootMsgID != 1 || th.Status != "open" || th.GrafanaURL != "https://grafana.example/x" || !th.StartedAt.Equal(t0) || !th.LastNotifiedAt.Equal(h.clock) || len(th.Alerts) != 1 {
		t.Errorf("thread: %+v", th)
	}
}

func TestPartialResolveRepliesAndEdits(t *testing.T) {
	h := newHarness(t, nil, link("https://grafana.example/x"))
	h.handle(t, payload(pAlert("1", "firing"), pAlert("2", "firing")))
	h.clock = h.clock.Add(time.Minute)
	h.handle(t, payload(pAlert("1", "firing"), pAlert("2", "resolved")))

	if len(h.f.Sent) != 2 {
		t.Fatalf("sent: %+v", h.f.Sent)
	}
	if r := h.f.Sent[1]; r.ReplyTo != 1 || !strings.Contains(r.HTML, "resolved") {
		t.Errorf("resolved reply: %+v", r)
	}
	if len(h.f.Edits) != 1 || h.f.Edits[0].MsgID != 1 {
		t.Fatalf("edits: %+v", h.f.Edits)
	}
	ed := h.f.Edits[0]
	if !hasAck(ed.Keyboard) || len(ed.Keyboard) != 2 || ed.Keyboard[1][0].URL != "https://grafana.example/x" {
		t.Errorf("open root edit lost its buttons: %+v", ed.Keyboard)
	}
	for _, want := range []string{"🔴 <b>Scrape target down</b>", "🖥 <b>192.168.10.1:8888</b>", "✅ <b>192.168.10.2:8888</b>", "lasted 1h"} {
		if !strings.Contains(ed.HTML, want) {
			t.Errorf("edited root missing %q:\n%s", want, ed.HTML)
		}
	}
	if strings.Contains(ed.HTML, "Resolved:") || strings.Contains(ed.HTML, "· 2 alerts") {
		t.Errorf("edited root wrong state:\n%s", ed.HTML)
	}
	th, _ := h.s.OpenThread(payload().GroupKey)
	if th == nil || th.Status != "open" || !th.Alerts["2"].Resolved || th.Alerts["1"].Resolved {
		t.Errorf("thread: %+v", th)
	}
}

func TestFullResolveClosesThread(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing"), pAlert("2", "firing")))
	h.clock = t0.Add(13*time.Hour + 12*time.Minute)
	h.handle(t, payload(pAlert("1", "resolved"), pAlert("2", "resolved")))

	if len(h.f.Sent) != 2 {
		t.Fatalf("sent (want root + closed only): %+v", h.f.Sent)
	}
	if r := h.f.Sent[1]; r.ReplyTo != 1 || r.HTML != "✅ Resolved · lasted 13h12m" {
		t.Errorf("closed reply: %+v", r)
	}
	if len(h.f.Edits) != 1 {
		t.Fatalf("edits: %+v", h.f.Edits)
	}
	ed := h.f.Edits[0]
	if ed.MsgID != 1 || ed.Keyboard == nil || len(ed.Keyboard) != 0 || !strings.Contains(ed.HTML, "✅ <b>Resolved: Scrape target down</b>") {
		t.Errorf("closed edit: %+v", ed)
	}
	if th, _ := h.s.OpenThread(payload().GroupKey); th != nil {
		t.Errorf("thread still open: %+v", th)
	}
	if th, _ := h.s.ThreadByRoot(1); th == nil || th.Status != "closed" {
		t.Errorf("closed thread: %+v", th)
	}

	h.handle(t, payload(pAlert("1", "firing")))
	if len(h.f.Sent) != 3 || h.f.Sent[2].ReplyTo != 0 || len(h.f.Sent[2].Keyboard) == 0 {
		t.Fatalf("new root: %+v", h.f.Sent)
	}
	th, _ := h.s.OpenThread(payload().GroupKey)
	if th == nil || th.RootMsgID != 3 {
		t.Errorf("new thread: %+v", th)
	}
}

func TestReminderSuppressedWhenAcked(t *testing.T) {
	h := newHarness(t, nil, nil)
	p := payload(pAlert("1", "firing"))
	h.handle(t, p)
	h.clock = h.clock.Add(time.Hour)
	h.handle(t, p)

	if len(h.f.Sent) != 2 || h.f.Sent[1].ReplyTo != 1 || !strings.HasPrefix(h.f.Sent[1].HTML, "⏰ Still firing") {
		t.Fatalf("reminder: %+v", h.f.Sent)
	}
	th, _ := h.s.OpenThread(p.GroupKey)
	if !th.LastNotifiedAt.Equal(h.clock) {
		t.Errorf("LastNotifiedAt %v, want %v", th.LastNotifiedAt, h.clock)
	}
	ack := h.clock
	th.AckedAt = &ack
	if err := h.s.SaveThread(th); err != nil {
		t.Fatal(err)
	}

	h.clock = h.clock.Add(time.Hour)
	h.handle(t, p)
	if len(h.f.Sent) != 2 || len(h.f.Edits) != 0 {
		t.Errorf("acked thread notified: sent %+v edits %+v", h.f.Sent, h.f.Edits)
	}
}

func TestDuplicatePayloadIsIdempotent(t *testing.T) {
	h := newHarness(t, ctxReply("ctx"), nil)
	p := payload(pAlert("1", "firing"))
	h.handle(t, p)
	h.clock = h.clock.Add(10 * time.Second)
	h.handle(t, p)

	if len(h.f.Sent) != 2 {
		t.Fatalf("want root + context reply, got %+v", h.f.Sent)
	}
	if h.f.Sent[0].ReplyTo != 0 || h.f.Sent[1].HTML != "ctx" {
		t.Errorf("sent: %+v", h.f.Sent)
	}
	if len(h.f.Edits) != 0 {
		t.Errorf("edits: %+v", h.f.Edits)
	}
}

func TestResolvedWithoutThreadPostsStandalone(t *testing.T) {
	h := newHarness(t, ctxReply("ctx"), link("https://g"))
	h.handle(t, payload(pAlert("1", "resolved")))

	if len(h.f.Sent) != 1 {
		t.Fatalf("sent: %+v", h.f.Sent)
	}
	m := h.f.Sent[0]
	if m.Topic != alertsTopic || m.ReplyTo != 0 || m.Keyboard != nil {
		t.Errorf("msg: %+v", m)
	}
	for _, want := range []string{"✅ <b>Resolved: Scrape target down</b>", "lasted 1h"} {
		if !strings.Contains(m.HTML, want) {
			t.Errorf("missing %q in %q", want, m.HTML)
		}
	}
	if th, _ := h.s.ThreadByRoot(1); th != nil {
		t.Errorf("thread persisted: %+v", th)
	}
}

func TestSendFailureLeavesNoThread(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.f.FailNext = errors.New("429 too many requests")
	if err := h.e.Handle(context.Background(), payload(pAlert("1", "firing"))); err == nil {
		t.Fatal("want error")
	}
	h.e.Wait()
	if th, err := h.s.OpenThread(payload().GroupKey); th != nil || err != nil {
		t.Errorf("thread persisted: %+v %v", th, err)
	}
	// Alertmanager retries: now succeeds.
	h.handle(t, payload(pAlert("1", "firing")))
	if th, _ := h.s.OpenThread(payload().GroupKey); th == nil || th.RootMsgID != 1 {
		t.Errorf("retry thread: %+v", th)
	}
}

func TestDuplicateClosingPayloadIsIdempotent(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing")))
	h.clock = h.clock.Add(time.Hour)
	closing := payload(pAlert("1", "resolved"))
	h.handle(t, closing)
	h.clock = h.clock.Add(10 * time.Second)
	h.handle(t, closing) // Alertmanager retry after a lost response

	if len(h.f.Sent) != 2 {
		t.Fatalf("want root + one closed reply, got %+v", h.f.Sent)
	}
	if r := h.f.Sent[1]; r.ReplyTo != 1 || !strings.HasPrefix(r.HTML, "✅ Resolved · lasted") {
		t.Errorf("closed reply: %+v", r)
	}
	if len(h.f.Edits) != 1 {
		t.Errorf("edits: %+v", h.f.Edits)
	}
}

func TestNewAlertLowersStartedAt(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing")))
	early := pAlert("2", "firing")
	early.StartsAt = t0.Add(-time.Hour)
	h.handle(t, payload(pAlert("1", "firing"), early))
	th, _ := h.s.OpenThread(payload().GroupKey)
	if th == nil || !th.StartedAt.Equal(early.StartsAt) {
		t.Errorf("StartedAt: %+v", th)
	}
}

func TestPayloadHashOrderIndependent(t *testing.T) {
	a, b := payload(pAlert("1", "firing"), pAlert("2", "resolved")), payload(pAlert("2", "resolved"), pAlert("1", "firing"))
	if payloadHash(a) != payloadHash(b) || payloadHash(a) == payloadHash(payload(pAlert("1", "firing"))) {
		t.Error("hash")
	}
}

func TestRefireAfterSilencedResolveOpensNewThread(t *testing.T) {
	h := newHarness(t, ctxReply("ctx"), link("https://g"))
	h.handle(t, payload(pAlert("1", "firing")))
	th, _ := h.s.OpenThread(payload().GroupKey)
	ack := h.clock
	th.AckedAt = &ack
	if err := h.s.SaveThread(th); err != nil {
		t.Fatal(err)
	}
	// The resolved notification was muted by a silence; days later the same
	// fingerprint fires again with a new StartsAt.
	h.clock = t0.Add(72 * time.Hour)
	refire := pAlert("1", "firing")
	refire.StartsAt = t0.Add(72*time.Hour - 2*time.Minute)
	h.handle(t, payload(refire))

	if len(h.f.Sent) != 4 {
		t.Fatalf("want old root+ctx, new root+ctx; got %+v", h.f.Sent)
	}
	nr := h.f.Sent[2]
	if nr.ReplyTo != 0 || !hasAck(nr.Keyboard) || !strings.Contains(nr.HTML, "Scrape target down") || strings.Contains(nr.HTML, "acked") {
		t.Errorf("new root: %+v", nr)
	}
	if c := h.f.Sent[3]; c.ReplyTo != 3 || c.HTML != "ctx" {
		t.Errorf("new context reply: %+v", c)
	}
	if len(h.f.Edits) != 1 {
		t.Fatalf("edits: %+v", h.f.Edits)
	}
	ed := h.f.Edits[0]
	if ed.MsgID != 1 || ed.Keyboard == nil || len(ed.Keyboard) != 0 ||
		!strings.Contains(ed.HTML, "✅ <b>Resolved: Scrape target down</b>") || !strings.Contains(ed.HTML, "resolved while silenced") {
		t.Errorf("old root edit: %+v", ed)
	}
	old, _ := h.s.ThreadByRoot(1)
	if old == nil || old.Status != "closed" || !old.Alerts["1"].Resolved {
		t.Errorf("old thread: %+v", old)
	}
	cur, _ := h.s.OpenThread(payload().GroupKey)
	if cur == nil || cur.RootMsgID != 3 || cur.AckedAt != nil || !cur.StartedAt.Equal(refire.StartsAt) {
		t.Errorf("new thread: %+v", cur)
	}

	// Alertmanager retries the same payload: idempotent.
	h.clock = h.clock.Add(10 * time.Second)
	h.handle(t, payload(refire))
	if len(h.f.Sent) != 4 || len(h.f.Edits) != 1 {
		t.Errorf("retry notified: sent %+v edits %+v", h.f.Sent, h.f.Edits)
	}
}

func TestPartialRefireJoinsThread(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing"), pAlert("2", "firing")))
	h.clock = h.clock.Add(time.Hour)
	refire := pAlert("2", "firing")
	refire.StartsAt = t0.Add(50 * time.Minute)
	h.handle(t, payload(pAlert("1", "firing"), refire))

	if len(h.f.Sent) != 2 {
		t.Fatalf("sent: %+v", h.f.Sent)
	}
	if r := h.f.Sent[1]; r.ReplyTo != 1 || !strings.HasPrefix(r.HTML, "🔴 +1") || !strings.Contains(r.HTML, "192.168.10.2") {
		t.Errorf("new firing reply: %+v", r)
	}
	th, _ := h.s.OpenThread(payload().GroupKey)
	if th == nil || th.RootMsgID != 1 || !th.Alerts["2"].StartsAt.Equal(refire.StartsAt) {
		t.Errorf("thread: %+v", th)
	}
}

func TestReminderAfterResolvedAlertDropsOut(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing"), pAlert("2", "firing")))
	h.clock = h.clock.Add(time.Minute)
	h.handle(t, payload(pAlert("1", "firing"), pAlert("2", "resolved")))
	// Next repeat: alert 2 has aged out of the payload; only 1 is left.
	h.clock = h.clock.Add(time.Hour)
	h.handle(t, payload(pAlert("1", "firing")))

	if len(h.f.Sent) != 3 || h.f.Sent[2].ReplyTo != 1 || !strings.HasPrefix(h.f.Sent[2].HTML, "⏰ Still firing") {
		t.Fatalf("want reminder, sent %+v", h.f.Sent)
	}
	th, _ := h.s.OpenThread(payload().GroupKey)
	if th == nil || !th.LastNotifiedAt.Equal(h.clock) {
		t.Errorf("thread: %+v", th)
	}
}

func groupPayload(gk string, as ...Alert) Payload {
	p := payload(as...)
	p.GroupKey = gk
	return p
}

func TestReconcileClosesThreadsGoneFromAlertmanager(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, groupPayload("gone", pAlert("1", "firing")))
	h.handle(t, groupPayload("live", pAlert("2", "firing")))
	h.clock = h.clock.Add(time.Hour)

	if err := h.e.Reconcile(context.Background(), func(context.Context) (map[string]bool, error) {
		return nil, errors.New("connection refused")
	}); err == nil {
		t.Fatal("want error")
	}
	if len(h.f.Edits) != 0 {
		t.Fatalf("edited on error: %+v", h.f.Edits)
	}
	if th, _ := h.s.OpenThread("gone"); th == nil {
		t.Fatal("closed on error")
	}

	active := map[string]bool{"2": true, "unrelated": true}
	h.reconcile(t, active)
	h.clock = h.clock.Add(reconcileAbsentFor)
	h.reconcile(t, active)
	if th, _ := h.s.OpenThread("gone"); th != nil {
		t.Errorf("gone thread still open: %+v", th)
	}
	if th, _ := h.s.OpenThread("live"); th == nil {
		t.Error("live thread closed")
	}
	if len(h.f.Edits) != 1 {
		t.Fatalf("edits: %+v", h.f.Edits)
	}
	ed := h.f.Edits[0]
	if ed.MsgID != 1 || len(ed.Keyboard) != 0 || !strings.Contains(ed.HTML, "✅ <b>Resolved: Scrape target down</b>") || !strings.Contains(ed.HTML, "resolved while silenced") {
		t.Errorf("edit: %+v", ed)
	}
	if len(h.f.Sent) != 2 {
		t.Errorf("reconcile sent messages: %+v", h.f.Sent)
	}
}

func TestReconcileSkipsThreadUpdatedDuringFetch(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, groupPayload("g", pAlert("1", "firing")))
	h.reconcile(t, map[string]bool{"other": true})
	h.clock = h.clock.Add(time.Hour) // absence window elapsed
	fetch := func(ctx context.Context) (map[string]bool, error) {
		// A webhook lands while the Alertmanager request is in flight.
		if err := h.e.Handle(ctx, groupPayload("g", pAlert("1", "firing"), pAlert("3", "firing"))); err != nil {
			t.Error(err)
		}
		return map[string]bool{"other": true}, nil
	}
	if err := h.e.Reconcile(context.Background(), fetch); err != nil {
		t.Fatal(err)
	}
	if th, _ := h.s.OpenThread("g"); th == nil {
		t.Error("thread updated during fetch was closed")
	}
}

func (h *harness) reconcile(t *testing.T, active map[string]bool) {
	t.Helper()
	if err := h.e.Reconcile(context.Background(), func(context.Context) (map[string]bool, error) { return active, nil }); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) isOpen(gk string) bool {
	th, _ := h.s.OpenThread(gk)
	return th != nil
}

func TestReconcileSingleAbsentTickDoesNotClose(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing")))
	h.clock = h.clock.Add(time.Hour)
	// The rule stopped firing: Alertmanager already dropped the alert, but
	// the resolved webhook waits for the next group flush.
	h.reconcile(t, map[string]bool{})
	if !h.isOpen(payload().GroupKey) || len(h.f.Edits) != 0 {
		t.Fatalf("closed on one absent tick: edits %+v", h.f.Edits)
	}
	h.clock = h.clock.Add(4 * time.Minute)
	h.handle(t, payload(pAlert("1", "resolved")))

	if len(h.f.Sent) != 2 {
		t.Fatalf("want root + in-thread resolved reply, got %+v", h.f.Sent)
	}
	if r := h.f.Sent[1]; r.ReplyTo != 1 || !strings.HasPrefix(r.HTML, "✅ Resolved · lasted") {
		t.Errorf("resolved reply: %+v", r)
	}
	if len(h.f.Edits) != 1 || h.f.Edits[0].MsgID != 1 || strings.Contains(h.f.Edits[0].HTML, "silenced") ||
		!strings.Contains(h.f.Edits[0].HTML, "✅ <b>Resolved: Scrape target down</b>") {
		t.Errorf("root edit: %+v", h.f.Edits)
	}
}

func TestReconcileClosesAfterAbsentWindow(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing")))
	gk := payload().GroupKey
	h.reconcile(t, map[string]bool{"other": true})
	h.clock = h.clock.Add(10 * time.Minute)
	h.reconcile(t, map[string]bool{"other": true})
	if !h.isOpen(gk) {
		t.Fatal("closed after 10m absent")
	}
	h.clock = h.clock.Add(5 * time.Minute)
	h.reconcile(t, map[string]bool{"other": true})
	if h.isOpen(gk) {
		t.Fatal("still open after 15m absent")
	}
	if len(h.f.Edits) != 1 || !strings.Contains(h.f.Edits[0].HTML, "resolved while silenced") {
		t.Errorf("edits: %+v", h.f.Edits)
	}
}

func TestReconcileAbsenceResetsOnReappear(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing")))
	gk := payload().GroupKey
	steps := []struct {
		after    time.Duration
		active   map[string]bool
		wantOpen bool
	}{
		{0, map[string]bool{}, true},                         // absent from T
		{10 * time.Minute, map[string]bool{"1": true}, true}, // back: reset
		{10 * time.Minute, map[string]bool{}, true},          // absent again from T+20
		{10 * time.Minute, map[string]bool{}, true},          // 10m
		{5 * time.Minute, map[string]bool{}, false},          // 15m: close
	}
	for i, st := range steps {
		h.clock = h.clock.Add(st.after)
		h.reconcile(t, st.active)
		if got := h.isOpen(gk); got != st.wantOpen {
			t.Fatalf("step %d: open=%v want %v", i, got, st.wantOpen)
		}
	}
}

func TestReconcileAbsenceResetsOnHashChange(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.handle(t, payload(pAlert("1", "firing")))
	gk := payload().GroupKey
	h.reconcile(t, map[string]bool{})
	h.clock = h.clock.Add(5 * time.Minute)
	h.handle(t, payload(pAlert("1", "firing"), pAlert("3", "firing")))
	h.clock = h.clock.Add(10 * time.Minute)
	h.reconcile(t, map[string]bool{}) // 15m since first absence, but the hash changed
	if !h.isOpen(gk) {
		t.Fatal("closed although a webhook changed the thread")
	}
	h.clock = h.clock.Add(reconcileAbsentFor)
	h.reconcile(t, map[string]bool{})
	if h.isOpen(gk) {
		t.Fatal("still open after a full window with the new hash")
	}
}
