package media

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

const mediaTopic = 9

var nyc = func() *time.Location {
	l, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	return l
}()

type dh struct {
	b     *Batcher
	s     *store.Store
	f     *tg.Fake
	cfg   *config.Config
	clock time.Time
}

func newDH(t *testing.T) *dh {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return newDHWith(t, s)
}

func newDHWith(t *testing.T, s *store.Store) *dh {
	cfg := &config.Config{Location: nyc, DigestWindow: 3 * time.Minute}
	cfg.Topics.Media = mediaTopic
	h := &dh{s: s, f: tg.NewFake(), cfg: cfg, clock: time.Date(2026, 12, 13, 20, 38, 0, 0, nyc)}
	h.b = NewBatcher(s, h.f, cfg)
	h.b.now = func() time.Time { return h.clock }
	return h
}

func sub(title, lang string) Event {
	return Event{App: "Bazarr", Kind: "Subtitles", Key: "Bazarr/Subtitles", Title: title, Detail: lang}
}

func TestFourBazarrEventsBecomeOneDigest(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	evs := []Event{sub("Spider-Man", "en"), sub("Spider-Man", "ru"), sub("Dune", "en"), sub("Alien", "fr")}
	for i, e := range evs {
		h.clock = time.Date(2026, 12, 13, 20, 38, 0, 0, nyc).Add(time.Duration(i) * 20 * time.Second)
		if err := h.b.Add(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	h.clock = time.Date(2026, 12, 13, 20, 40, 59, 0, nyc)
	if err := h.b.Flush(ctx); err != nil || len(h.f.Sent) != 0 {
		t.Fatalf("early flush: err=%v sent=%d", err, len(h.f.Sent))
	}
	h.clock = time.Date(2026, 12, 13, 20, 41, 0, 0, nyc)
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	want := "🎬 Bazarr · 4 subtitles · 20:38–20:39\n• Spider-Man — en, ru\n• Dune — en\n• Alien — fr"
	if len(h.f.Sent) != 1 || h.f.Sent[0].HTML != want || h.f.Sent[0].Topic != mediaTopic {
		t.Fatalf("sent = %+v\nwant %q", h.f.Sent, want)
	}
	if p, _ := h.s.PendingDigests(); len(p) != 0 {
		t.Fatalf("still pending: %v", p)
	}
}

func TestFixedWindowNotSliding(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	t0 := h.clock
	h.b.Add(ctx, sub("A", "en"))
	h.clock = t0.Add(2*time.Minute + 50*time.Second)
	h.b.Add(ctx, sub("B", "en"))
	h.clock = t0.Add(3 * time.Minute)
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || !strings.Contains(h.f.Sent[0].HTML, "• A") || !strings.Contains(h.f.Sent[0].HTML, "• B") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	h.clock = t0.Add(3*time.Minute + 10*time.Second)
	h.b.Add(ctx, sub("C", "en"))
	h.clock = t0.Add(3*time.Minute + 20*time.Second)
	h.b.Flush(ctx)
	if len(h.f.Sent) != 1 {
		t.Fatalf("new window flushed early: %d", len(h.f.Sent))
	}
	h.clock = t0.Add(6*time.Minute + 10*time.Second)
	h.b.Flush(ctx)
	if len(h.f.Sent) != 2 {
		t.Fatalf("second window not flushed: %d", len(h.f.Sent))
	}
}

func TestImmediateBypassesWindow(t *testing.T) {
	h := newDH(t)
	e := Event{App: "Sonarr", Kind: "Health", Key: "Sonarr/Health", Title: "Indexer down", Immediate: true}
	if err := h.b.Add(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || h.f.Sent[0].Topic != mediaTopic {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	if p, _ := h.s.PendingDigests(); len(p) != 0 {
		t.Fatalf("immediate event persisted: %v", p)
	}
	h.f.FailNext = errors.New("boom")
	if err := h.b.Add(context.Background(), e); err == nil {
		t.Fatal("want send error")
	}
}

func TestSingleEventRendersPlain(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, Event{App: "Radarr", Kind: "Download", Key: "Radarr/Download", Title: "A <b> & B", Detail: "1080p", Link: "https://x/y?a=1&b=2"})
	h.clock = h.clock.Add(3 * time.Minute)
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	want := "<b>Radarr · Imported</b>\nA &lt;b&gt; &amp; B · 1080p\n<a href=\"https://x/y?a=1&amp;b=2\">Open</a>"
	if len(h.f.Sent) != 1 || h.f.Sent[0].HTML != want {
		t.Fatalf("sent = %+v\nwant %q", h.f.Sent, want)
	}
}

func TestPendingWindowSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := newDHWith(t, s)
	ctx := context.Background()
	h.b.Add(ctx, sub("A", "en"))
	h.b.Add(ctx, sub("B", "ru"))
	s.Close()

	s2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	h2 := newDHWith(t, s2)
	h2.clock = h.clock.Add(4 * time.Minute)
	if err := h2.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h2.f.Sent) != 1 || !strings.Contains(h2.f.Sent[0].HTML, "2 subtitles") {
		t.Fatalf("sent = %+v", h2.f.Sent)
	}
}

func TestFlushFailureKeepsEvents(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, sub("A", "en"))
	h.b.Add(ctx, sub("B", "en"))
	h.clock = h.clock.Add(3 * time.Minute)
	h.f.FailNext = errors.New("429")
	if err := h.b.Flush(ctx); err == nil {
		t.Fatal("want error")
	}
	if p, _ := h.s.PendingDigests(); len(p["Bazarr/Subtitles"]) != 2 {
		t.Fatalf("events lost: %v", p)
	}
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || !strings.Contains(h.f.Sent[0].HTML, "2 subtitles") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
}

func TestFlushFailureDoesNotBlockOtherKeys(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, Event{App: "Radarr", Kind: "Grab", Key: "Radarr/Grab", Title: "R"})
	h.b.Add(ctx, sub("S", "en"))
	h.clock = h.clock.Add(3 * time.Minute)
	h.f.FailNext = errors.New("429")
	if err := h.b.Flush(ctx); err == nil {
		t.Fatal("want error")
	}
	// Keys sort: Bazarr/Subtitles fails first, Radarr/Grab still sent.
	if len(h.f.Sent) != 1 || !strings.Contains(h.f.Sent[0].HTML, "Radarr") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	if p, _ := h.s.PendingDigests(); len(p) != 1 || len(p["Bazarr/Subtitles"]) != 1 {
		t.Fatalf("pending = %v", p)
	}
}

func TestDigestRenderTruncates(t *testing.T) {
	var evs []Event
	for i := 0; i < 300; i++ {
		evs = append(evs, sub(fmt.Sprintf("Фильм <%d> & %s", i, strings.Repeat("x", 40)), "en"))
	}
	now := time.Date(2026, 12, 13, 20, 38, 0, 0, nyc)
	out := RenderDigest(evs, now, now, nyc)
	if n := utf8.RuneCountInString(out); n > 4096 {
		t.Fatalf("len %d > 4096", n)
	}
	if !strings.Contains(out, "…and ") || !strings.Contains(out, "&lt;") {
		t.Fatalf("missing truncation or escaping: %.200q", out)
	}
	if !strings.HasPrefix(out, "🎬 Bazarr · 300 subtitles · 20:38–20:38") {
		t.Fatalf("header: %.80q", out)
	}
}

func TestSingleEventLinkSchemeChecked(t *testing.T) {
	for _, c := range []struct {
		link, want, notWant string
	}{
		{"https://x/y", `<a href="https://x/y">Open</a>`, ""},
		{"HTTP://x/y", `<a href="HTTP://x/y">Open</a>`, ""},
		{"javascript:alert(1)", "\njavascript:alert(1)", "<a "},
		{"tg://resolve?domain=x", "\ntg://resolve?domain=x", "<a "},
		{"/relative/path", "\n/relative/path", "<a "},
	} {
		got := renderSingle(Event{App: "Radarr", Kind: "Download", Title: "t", Link: c.link})
		if !strings.Contains(got, c.want) || (c.notWant != "" && strings.Contains(got, c.notWant)) {
			t.Errorf("link %q rendered %q", c.link, got)
		}
	}
}
