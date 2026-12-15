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

func TestFourBazarrEventsBecomeOneLiveDigest(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	evs := []Event{sub("Spider-Man", "en"), sub("Spider-Man", "ru"), sub("Dune", "en"), sub("Alien", "fr")}
	for i, e := range evs {
		h.clock = time.Date(2026, 12, 13, 20, 38, 0, 0, nyc).Add(time.Duration(i) * 20 * time.Second)
		if err := h.b.Add(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	// First event posted at once; the rest only mark the message for an edit.
	if len(h.f.Sent) != 1 || h.f.Sent[0].Topic != mediaTopic || len(h.f.Edits) != 0 {
		t.Fatalf("sent = %+v edits = %+v", h.f.Sent, h.f.Edits)
	}
	if !strings.Contains(h.f.Sent[0].HTML, "Spider-Man · en") {
		t.Fatalf("first message: %q", h.f.Sent[0].HTML)
	}
	h.clock = time.Date(2026, 12, 13, 20, 39, 5, 0, nyc)
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	want := "🎬 Bazarr · 4 subtitles · 20:38–20:39\n• Spider-Man — en, ru\n• Dune — en\n• Alien — fr"
	if len(h.f.Sent) != 1 || len(h.f.Edits) != 1 || h.f.Edits[0].MsgID != 1 || h.f.Edits[0].HTML != want {
		t.Fatalf("edits = %+v\nwant %q", h.f.Edits, want)
	}
}

func TestFirstEventPostsImmediately(t *testing.T) {
	h := newDH(t)
	h.b.Add(context.Background(), Event{App: "Radarr", Kind: "Download", Key: "Radarr/Download", Title: "A <b> & B", Detail: "1080p", Link: "https://x/y?a=1&b=2"})
	want := "<b>Radarr · Imported</b>\nA &lt;b&gt; &amp; B · 1080p\n<a href=\"https://x/y?a=1&amp;b=2\">Open</a>"
	if len(h.f.Sent) != 1 || h.f.Sent[0].HTML != want || h.f.Sent[0].Topic != mediaTopic {
		t.Fatalf("sent = %+v\nwant %q", h.f.Sent, want)
	}
}

func TestEditOnlyWhenNewEvents(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, sub("A", "en"))
	h.b.Flush(ctx)
	if len(h.f.Edits) != 0 {
		t.Fatalf("edited without new events: %+v", h.f.Edits)
	}
	h.clock = h.clock.Add(10 * time.Second)
	h.b.Add(ctx, sub("B", "en"))
	h.b.Flush(ctx)
	h.b.Flush(ctx)
	if len(h.f.Edits) != 1 {
		t.Fatalf("want exactly one edit, got %+v", h.f.Edits)
	}
}

func TestQuietWindowClosesBurst(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	t0 := h.clock
	h.b.Add(ctx, sub("A", "en"))
	h.clock = t0.Add(2*time.Minute + 50*time.Second)
	h.b.Add(ctx, sub("B", "en")) // still inside the 3m quiet window: same message
	h.clock = t0.Add(5 * time.Minute)
	h.b.Flush(ctx) // last event 2m10s ago: edited, still open
	if len(h.f.Sent) != 1 || len(h.f.Edits) != 1 {
		t.Fatalf("sent=%d edits=%d", len(h.f.Sent), len(h.f.Edits))
	}
	h.clock = t0.Add(5*time.Minute + 50*time.Second) // 3m after B: burst over
	h.b.Flush(ctx)
	if p, _ := h.s.PendingDigests(); len(p) != 0 {
		t.Fatalf("closed burst kept events: %v", p)
	}
	h.clock = t0.Add(6 * time.Minute)
	h.b.Add(ctx, sub("C", "en"))
	if len(h.f.Sent) != 2 || !strings.Contains(h.f.Sent[1].HTML, "C · en") {
		t.Fatalf("next burst did not start a new message: %+v", h.f.Sent)
	}
}

func TestAddAfterQuietWithoutFlushStartsNewMessage(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	t0 := h.clock
	h.b.Add(ctx, sub("A", "en"))
	h.b.Add(ctx, sub("B", "en")) // marks the message dirty
	h.clock = t0.Add(4 * time.Minute)
	h.b.Add(ctx, sub("C", "en")) // old burst is over: finish it, then start anew
	if len(h.f.Edits) != 1 || !strings.Contains(h.f.Edits[0].HTML, "2 subtitles") || strings.Contains(h.f.Edits[0].HTML, "• C") {
		t.Fatalf("old burst not finalized: %+v", h.f.Edits)
	}
	if len(h.f.Sent) != 2 || !strings.Contains(h.f.Sent[1].HTML, "C · en") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	if ev, _ := h.s.DigestEvents("Bazarr/Subtitles"); len(ev) != 1 {
		t.Fatalf("new burst events = %d, want 1", len(ev))
	}
}

func TestLongBurstSplitsAfterMaxAge(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	t0 := h.clock
	for i := 0; i <= 31; i++ { // one event a minute: never 3m quiet
		h.clock = t0.Add(time.Duration(i) * time.Minute)
		h.b.Add(ctx, sub(fmt.Sprintf("E%d", i), "en"))
		h.b.Flush(ctx)
	}
	if len(h.f.Sent) != 2 {
		t.Fatalf("want a second message after %v, sent %d", burstMax, len(h.f.Sent))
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

func TestLiveDigestSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := newDHWith(t, s)
	ctx := context.Background()
	h.b.Add(ctx, sub("A", "en"))
	s.Close()

	s2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	h2 := newDHWith(t, s2)
	h2.f = h.f // same chat
	h2.b.tg = h.f
	h2.clock = h.clock.Add(time.Minute)
	h2.b.Add(ctx, sub("B", "ru"))
	if err := h2.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || len(h.f.Edits) != 1 || h.f.Edits[0].MsgID != 1 || !strings.Contains(h.f.Edits[0].HTML, "2 subtitles") {
		t.Fatalf("sent = %+v edits = %+v", h.f.Sent, h.f.Edits)
	}
}

func TestSendFailureRetriedByFlush(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.f.FailNext = errors.New("429")
	if err := h.b.Add(ctx, sub("A", "en")); err != nil {
		t.Fatalf("persisted event must be accepted: %v", err)
	}
	if len(h.f.Sent) != 0 {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	h.b.Add(ctx, sub("B", "en")) // no message yet: tries to post again
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || !strings.Contains(h.f.Sent[0].HTML, "2 subtitles") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
}

func TestEditFailureRetried(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, sub("A", "en"))
	h.b.Add(ctx, sub("B", "en"))
	h.f.FailNext = errors.New("429")
	if err := h.b.Flush(ctx); err == nil {
		t.Fatal("want error")
	}
	h.clock = h.clock.Add(4 * time.Minute) // past the quiet window: must still edit before closing
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Edits) != 1 || !strings.Contains(h.f.Edits[0].HTML, "2 subtitles") {
		t.Fatalf("edits = %+v", h.f.Edits)
	}
	if p, _ := h.s.PendingDigests(); len(p) != 0 {
		t.Fatalf("not closed after edit: %v", p)
	}
}

func TestDeletedMessageIsReposted(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, sub("A", "en"))
	h.b.Add(ctx, sub("B", "en"))
	h.f.FailNext = errors.New("Bad Request: message to edit not found")
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 2 || !strings.Contains(h.f.Sent[1].HTML, "2 subtitles") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	h.clock = h.clock.Add(10 * time.Second)
	h.b.Add(ctx, sub("C", "en"))
	h.b.Flush(ctx)
	if n := len(h.f.Edits); n != 1 || h.f.Edits[0].MsgID != 2 {
		t.Fatalf("edits after repost = %+v", h.f.Edits)
	}
}

func TestFlushFailureDoesNotBlockOtherKeys(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, Event{App: "Radarr", Kind: "Grab", Key: "Radarr/Grab", Title: "R1"})
	h.b.Add(ctx, sub("S1", "en"))
	h.b.Add(ctx, Event{App: "Radarr", Kind: "Grab", Key: "Radarr/Grab", Title: "R2"})
	h.b.Add(ctx, sub("S2", "en"))
	h.f.FailNext = errors.New("429")
	if err := h.b.Flush(ctx); err == nil {
		t.Fatal("want error")
	}
	// Keys sort: Bazarr/Subtitles fails first, Radarr/Grab still edited.
	if len(h.f.Edits) != 1 || !strings.Contains(h.f.Edits[0].HTML, "Radarr") {
		t.Fatalf("edits = %+v", h.f.Edits)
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
