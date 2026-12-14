package actions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/alerts"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

const (
	chatID = int64(-1001234567890)
	topic  = 7
	root   = 100
)

var clock = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

type fakeSil struct {
	created  []created
	expired  []string
	createEr error
	expireEr error
}

type created struct {
	matchers map[string]string
	d        time.Duration
	comment  string
}

func (f *fakeSil) Create(_ context.Context, m map[string]string, d time.Duration, c string) (string, error) {
	if f.createEr != nil {
		return "", f.createEr
	}
	f.created = append(f.created, created{m, d, c})
	return "sil-1", nil
}

func (f *fakeSil) Expire(_ context.Context, id string) error {
	if f.expireEr != nil {
		return f.expireEr
	}
	f.expired = append(f.expired, id)
	return nil
}

type env struct {
	h   *Handler
	s   *store.Store
	f   *tg.Fake
	sil *fakeSil
	th  *store.Thread
	eng *alerts.Engine
}

func setup(t *testing.T) *env {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	cfg := &config.Config{ChatID: chatID, Location: time.UTC}
	cfg.Topics.Alerts = topic
	f := tg.NewFake()
	sil := &fakeSil{}
	eng := alerts.NewEngine(s, f, cfg, nil, nil)
	h := NewHandler(s, f, eng, sil, cfg)
	h.now = func() time.Time { return clock }
	th := &store.Thread{
		GroupKey: "g", RootMsgID: root, Status: "open", StartedAt: clock.Add(-time.Hour),
		LastNotifiedAt: clock.Add(-time.Hour),
		Alerts:         map[string]store.AlertState{},
		CommonLabels:   map[string]string{"alertname": "X", "severity": "critical"},
	}
	if err := s.SaveThread(th); err != nil {
		t.Fatal(err)
	}
	return &env{h, s, f, sil, th, eng}
}

func (e *env) cb(data string, msg int) tg.Update {
	return tg.Update{ChatID: chatID, Callback: &tg.Callback{ID: "c", MessageID: msg, Data: data, From: "vlad"}}
}

func (e *env) react(msg int, emoji ...string) tg.Update {
	return tg.Update{ChatID: chatID, Reaction: &tg.Reaction{MessageID: msg, Added: emoji, From: "vlad"}}
}

func (e *env) run(t *testing.T, us ...tg.Update) {
	t.Helper()
	ch := make(chan tg.Update, len(us))
	for _, u := range us {
		ch <- u
	}
	close(ch)
	e.h.Run(context.Background(), ch)
}

func (e *env) thread(t *testing.T) *store.Thread {
	t.Helper()
	th, err := e.s.ThreadByRoot(root)
	if err != nil || th == nil {
		t.Fatalf("thread: %v %v", th, err)
	}
	return th
}

func TestAckButtonSetsAckedAndRefreshes(t *testing.T) {
	e := setup(t)
	e.run(t, e.cb("ack", root))
	th := e.thread(t)
	if th.AckedAt == nil || !th.AckedAt.Equal(clock) {
		t.Fatalf("AckedAt = %v", th.AckedAt)
	}
	if len(e.f.Edits) != 1 || e.f.Edits[0].MsgID != root {
		t.Fatalf("edits = %+v", e.f.Edits)
	}
	if len(e.f.Answers) != 1 || e.f.Answers[0] != "Acked" {
		t.Fatalf("answers = %v", e.f.Answers)
	}
}

func TestAckAlreadyAcked(t *testing.T) {
	e := setup(t)
	e.run(t, e.cb("ack", root), e.cb("ack", root))
	if len(e.f.Edits) != 2 {
		t.Fatalf("edits = %d", len(e.f.Edits))
	}
	if got := e.f.Answers[1]; got != "Already acked" {
		t.Fatalf("answer = %q", got)
	}
}

func TestEyesReactionAcks(t *testing.T) {
	e := setup(t)
	e.run(t, e.react(root, "👀"))
	if e.thread(t).AckedAt == nil {
		t.Fatal("not acked")
	}
	if len(e.f.Answers) != 0 {
		t.Fatalf("answers = %v", e.f.Answers)
	}
}

func TestSilenceButtonCreatesSilenceWithCommonLabels(t *testing.T) {
	e := setup(t)
	e.run(t, e.cb("sil:1h", root))
	if len(e.sil.created) != 1 {
		t.Fatalf("created = %v", e.sil.created)
	}
	c := e.sil.created[0]
	if c.d != time.Hour || len(c.matchers) != 2 || c.matchers["alertname"] != "X" ||
		c.comment != "Silenced from Telegram by vlad · https://t.me/c/1234567890/100" {
		t.Fatalf("created = %+v", c)
	}
	if len(e.f.Sent) != 1 {
		t.Fatalf("sent = %v", e.f.Sent)
	}
	m := e.f.Sent[0]
	if !strings.Contains(m.HTML, "Silenced until") || m.ReplyTo != root || m.Topic != topic {
		t.Fatalf("msg = %+v", m)
	}
	if len(m.Keyboard) != 1 || m.Keyboard[0][0].Data != "unsil:sil-1" || m.Keyboard[0][0].Text != "🔔 Unsilence" {
		t.Fatalf("kb = %+v", m.Keyboard)
	}
	if e.f.Answers[0] != "Silenced 1h" {
		t.Fatalf("answers = %v", e.f.Answers)
	}
}

func TestSleepyReactionSilences24h(t *testing.T) {
	e := setup(t)
	e.run(t, e.react(root, "😴"))
	if len(e.sil.created) != 1 || e.sil.created[0].d != 24*time.Hour {
		t.Fatalf("created = %v", e.sil.created)
	}
}

func TestIgnoredReactionAndUnknownMessage(t *testing.T) {
	e := setup(t)
	e.run(t, e.react(root, "👍"), e.react(999, "😴"), e.cb("sil:1h", 999))
	if len(e.sil.created) != 0 || len(e.f.Sent) != 0 {
		t.Fatal("acted")
	}
	if len(e.f.Answers) != 1 || e.f.Answers[0] != "Unknown alert" {
		t.Fatalf("answers = %v", e.f.Answers)
	}
}

func TestEmptyCommonLabelsRefused(t *testing.T) {
	e := setup(t)
	e.th.CommonLabels = map[string]string{}
	e.s.SaveThread(e.th)
	e.run(t, e.cb("sil:24h", root))
	if len(e.sil.created) != 0 || e.f.Answers[0] != "Nothing to match" {
		t.Fatalf("created=%v answers=%v", e.sil.created, e.f.Answers)
	}
}

func TestClosedThreadAlreadyResolved(t *testing.T) {
	e := setup(t)
	e.th.Status = "closed"
	e.s.SaveThread(e.th)
	e.run(t, e.cb("ack", root), e.cb("sil:1h", root))
	if e.f.Answers[0] != "Already resolved" || e.f.Answers[1] != "Already resolved" {
		t.Fatalf("answers = %v", e.f.Answers)
	}
	if len(e.sil.created) != 0 || len(e.f.Edits) != 0 || e.thread(t).AckedAt != nil {
		t.Fatal("acted on closed thread")
	}
}

func TestSilencerErrorAnswered(t *testing.T) {
	e := setup(t)
	e.sil.createEr = errors.New("boom")
	e.run(t, e.cb("sil:1h", root))
	if e.f.Answers[0] != "Failed: boom" || len(e.f.Sent) != 0 {
		t.Fatalf("answers = %v", e.f.Answers)
	}
}

func TestUnknownAction(t *testing.T) {
	e := setup(t)
	e.run(t, e.cb("bogus", root))
	if e.f.Answers[0] != "Unknown action" {
		t.Fatalf("answers = %v", e.f.Answers)
	}
}

func TestUnsilenceExpires(t *testing.T) {
	e := setup(t)
	e.run(t, e.cb("sil:1h", root), e.cb("unsil:sil-1", 555))
	if len(e.sil.expired) != 1 || e.sil.expired[0] != "sil-1" {
		t.Fatalf("expired = %v", e.sil.expired)
	}
	if len(e.f.Edits) != 1 || e.f.Edits[0].MsgID != 555 || e.f.Edits[0].HTML != "🔔 Unsilenced" ||
		e.f.Edits[0].Keyboard == nil || len(e.f.Edits[0].Keyboard) != 0 {
		t.Fatalf("edits = %+v", e.f.Edits)
	}
	if e.f.Answers[1] != "Unsilenced" {
		t.Fatalf("answers = %v", e.f.Answers)
	}
}

func TestForeignChatIgnored(t *testing.T) {
	e := setup(t)
	u := e.cb("sil:1h", root)
	u.ChatID = 1
	r := e.react(root, "👀")
	r.ChatID = 1
	e.run(t, u, r)
	if len(e.sil.created) != 0 || len(e.f.Answers) != 0 || e.thread(t).AckedAt != nil {
		t.Fatal("foreign chat acted on")
	}
}

func TestAMClientPostsV2Silence(t *testing.T) {
	var body map[string]any
	var delPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			if r.URL.Path != "/api/v2/silences" {
				t.Errorf("path %s", r.URL.Path)
			}
			json.NewDecoder(r.Body).Decode(&body)
			w.Write([]byte(`{"silenceID":"abc"}`))
		case http.MethodDelete:
			delPath = r.URL.Path
		}
	}))
	defer srv.Close()
	am := NewAM(srv.URL+"/", srv.Client())
	id, err := am.Create(context.Background(), map[string]string{"b": "2", "a": "1"}, time.Hour, "why")
	if err != nil || id != "abc" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	ms := body["matchers"].([]any)
	if len(ms) != 2 || ms[0].(map[string]any)["name"] != "a" || ms[0].(map[string]any)["isRegex"] != false ||
		ms[1].(map[string]any)["isEqual"] != true {
		t.Fatalf("matchers = %v", ms)
	}
	if body["createdBy"] != "notify-bot" || body["comment"] != "why" {
		t.Fatalf("body = %v", body)
	}
	s, _ := time.Parse(time.RFC3339, body["startsAt"].(string))
	en, _ := time.Parse(time.RFC3339, body["endsAt"].(string))
	if en.Sub(s) != time.Hour {
		t.Fatalf("window %v", en.Sub(s))
	}
	if err := am.Expire(context.Background(), "abc"); err != nil || delPath != "/api/v2/silence/abc" {
		t.Fatalf("err=%v path=%q", err, delPath)
	}
}

func TestAMClientErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", 500)
	}))
	defer srv.Close()
	am := NewAM(srv.URL, nil)
	if _, err := am.Create(context.Background(), map[string]string{"a": "1"}, time.Hour, ""); err == nil {
		t.Fatal("want error")
	}
	if err := am.Expire(context.Background(), "x"); err == nil {
		t.Fatal("want error")
	}
}

func TestAckRetryRefreshesAfterFailedRefresh(t *testing.T) {
	e := setup(t)
	e.f.FailNext = errors.New("429")
	e.run(t, e.cb("ack", root))
	if !strings.HasPrefix(e.f.Answers[0], "Failed") || len(e.f.Edits) != 0 {
		t.Fatalf("answers=%v edits=%v", e.f.Answers, e.f.Edits)
	}
	e.run(t, e.cb("ack", root))
	if len(e.f.Edits) != 1 || e.f.Edits[0].MsgID != root || e.f.Answers[1] != "Already acked" {
		t.Fatalf("answers=%v edits=%v", e.f.Answers, e.f.Edits)
	}
}

func TestSilenceSendFailureRollsBack(t *testing.T) {
	e := setup(t)
	e.f.FailNext = errors.New("429")
	e.run(t, e.cb("sil:1h", root))
	if len(e.sil.expired) != 1 || e.sil.expired[0] != "sil-1" || !strings.HasPrefix(e.f.Answers[0], "Failed") {
		t.Fatalf("expired=%v answers=%v", e.sil.expired, e.f.Answers)
	}
	if ok, err := e.s.HasSilence("sil-1"); err != nil || ok {
		t.Fatalf("silence row left after rollback: %v %v", ok, err)
	}
}

func TestMessageLink(t *testing.T) {
	for _, c := range []struct {
		chat int64
		want string
	}{
		{-1001234567890, "https://t.me/c/1234567890/100"},
		{-4242, ""}, // basic group: no t.me/c link
		{42, ""},
	} {
		if got := messageLink(c.chat, 100); got != c.want {
			t.Errorf("messageLink(%d) = %q, want %q", c.chat, got, c.want)
		}
	}
}

func TestAMClientListsActiveFingerprints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/alerts" ||
			q.Get("active") != "true" || q.Get("silenced") != "true" || q.Get("inhibited") != "true" || q.Get("unprocessed") != "true" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		w.Write([]byte(`[{"fingerprint":"a","labels":{"x":"1"}},{"fingerprint":"b"}]`))
	}))
	defer srv.Close()
	got, err := NewAM(srv.URL, nil).ActiveFingerprints(context.Background())
	if err != nil || len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatalf("got %v err %v", got, err)
	}
}

func TestAMClientListErrorIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	if got, err := NewAM(srv.URL, nil).ActiveFingerprints(context.Background()); err == nil {
		t.Fatalf("want error, got %v", got)
	}
}

func TestHandleAndAckDoNotLoseUpdates(t *testing.T) {
	for i := 0; i < 50; i++ {
		e := setup(t)
		mk := func(fp string) alerts.Payload {
			return alerts.Payload{
				Version: "4", GroupKey: "gk", Status: "firing",
				CommonLabels: map[string]string{"alertname": "X"},
				Alerts: []alerts.Alert{{
					Status: "firing", Fingerprint: fp, StartsAt: clock,
					Labels:      map[string]string{"alertname": "X"},
					Annotations: map[string]string{},
				}},
			}
		}
		if err := e.eng.Handle(context.Background(), mk("a")); err != nil {
			t.Fatal(err)
		}
		th, err := e.s.OpenThread("gk")
		if err != nil || th == nil {
			t.Fatalf("thread %v %v", th, err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := e.eng.Handle(context.Background(), mk("b")); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			e.run(t, e.cb("ack", th.RootMsgID))
		}()
		wg.Wait()
		e.eng.Wait()
		got, err := e.s.OpenThread("gk")
		if err != nil || got == nil {
			t.Fatalf("thread %v %v", got, err)
		}
		if got.AckedAt == nil || len(got.Alerts) != 2 {
			t.Fatalf("iter %d: AckedAt=%v alerts=%d", i, got.AckedAt, len(got.Alerts))
		}
	}
}
