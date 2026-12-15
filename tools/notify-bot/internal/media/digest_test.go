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

func grab(ep string) Event {
	return Event{App: "Sonarr", Kind: "Grab", Key: "Sonarr/Grab", Title: "Californication " + ep, Detail: "NZBgeek"}
}

func TestFirstEventPostsImmediately(t *testing.T) {
	h := newDH(t)
	h.b.Add(context.Background(), Event{App: "Radarr", Kind: "Download", Key: "Radarr/Download", Title: "A <b> & B", Detail: "1080p", Link: "https://x/y?a=1&b=2"})
	want := "<b>Radarr · Imported</b>\nA &lt;b&gt; &amp; B · 1080p\n<a href=\"https://x/y?a=1&amp;b=2\">Open</a>"
	if len(h.f.Sent) != 1 || h.f.Sent[0].HTML != want || h.f.Sent[0].Topic != mediaTopic {
		t.Fatalf("sent = %+v\nwant %q", h.f.Sent, want)
	}
}

func TestAllMediaEventsShareOneMessage(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	t0 := h.clock
	evs := []Event{
		{App: "Sonarr", Kind: "SeriesAdd", Key: "Sonarr/SeriesAdd", Title: "Californication"},
		grab("S01E01"), grab("S01E02"),
		{App: "Seerr", Kind: "MEDIA_AUTO_APPROVED", Key: "Seerr/MEDIA_AUTO_APPROVED", Title: "Californication (2007)", Detail: "Requested by vlad"},
		sub("Spider-Man", "en"), sub("Spider-Man", "ru"),
	}
	for i, e := range evs {
		h.clock = t0.Add(time.Duration(i) * 15 * time.Second)
		if err := h.b.Add(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.f.Sent) != 1 || len(h.f.Edits) != 0 {
		t.Fatalf("sent = %+v edits = %+v", h.f.Sent, h.f.Edits)
	}
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	want := "🎬 Media · 6 events · 20:38–20:39\n" +
		"<b>Sonarr · Series added</b> — Californication\n" +
		"<b>Sonarr · 2 grabbed</b>\n" +
		"• Californication S01E01 — NZBgeek\n" +
		"• Californication S01E02 — NZBgeek\n" +
		"<b>Seerr · Request auto-approved</b> — Californication (2007) · Requested by vlad\n" +
		"<b>Bazarr · 2 subtitles</b>\n" +
		"• Spider-Man — en, ru"
	if len(h.f.Edits) != 1 || h.f.Edits[0].MsgID != 1 || h.f.Edits[0].HTML != want {
		t.Fatalf("edits = %+v\nwant %q", h.f.Edits, want)
	}
}

func TestRepeatedEventsWithoutNoun(t *testing.T) {
	got := RenderBurst([]Event{
		{App: "Sonarr", Kind: "Test", Key: "Sonarr/Test", Title: "Test notification"},
		{App: "Sonarr", Kind: "Test", Key: "Sonarr/Test", Title: "Test notification"},
		{App: "Sonarr", Kind: "Test", Key: "Sonarr/Test", Title: "Test notification"},
		{App: "Sonarr", Kind: "SeriesDelete", Key: "Sonarr/SeriesDelete", Title: "Californication"},
	}, h0, h0, nyc)
	want := "🎬 Media · 4 events · 20:38–20:38\n<b>Sonarr · Test ×3</b>\n• Test notification\n<b>Sonarr · Series deleted</b> — Californication"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

var h0 = time.Date(2026, 12, 13, 20, 38, 0, 0, nyc)

func TestEditOnlyWhenNewEvents(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, sub("A", "en"))
	h.b.Flush(ctx)
	if len(h.f.Edits) != 0 {
		t.Fatalf("edited without new events: %+v", h.f.Edits)
	}
	h.clock = h.clock.Add(10 * time.Second)
	h.b.Add(ctx, grab("S01E01"))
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
	h.b.Add(ctx, grab("S01E01")) // any app, inside the 3m quiet window: same message
	h.clock = t0.Add(5 * time.Minute)
	h.b.Flush(ctx) // last event 2m10s ago: edited, still open
	if len(h.f.Sent) != 1 || len(h.f.Edits) != 1 {
		t.Fatalf("sent=%d edits=%d", len(h.f.Sent), len(h.f.Edits))
	}
	h.clock = t0.Add(5*time.Minute + 50*time.Second) // 3m after the last event: burst over
	h.b.Flush(ctx)
	if all, _ := h.s.AllDigestEvents(); len(all) != 0 {
		t.Fatalf("closed burst kept events: %v", all)
	}
	h.clock = t0.Add(6 * time.Minute)
	h.b.Add(ctx, sub("C", "en"))
	if len(h.f.Sent) != 2 || !strings.Contains(h.f.Sent[1].HTML, "C · en") {
		t.Fatalf("next burst did not start a new message: %+v", h.f.Sent)
	}
}

func TestEventJustAfterQuietWindowStartsNewMessage(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	t0 := h.clock
	h.b.Add(ctx, sub("A", "en"))
	h.clock = t0.Add(3*time.Minute - time.Second)
	h.b.Add(ctx, sub("B", "en")) // 2:59 after A: joins
	h.clock = h.clock.Add(3*time.Minute + time.Second)
	h.b.Add(ctx, sub("C", "en")) // 3:01 after B, no Flush in between: new message
	if len(h.f.Sent) != 2 || !strings.Contains(h.f.Sent[1].HTML, "C · en") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	if len(h.f.Edits) != 1 || !strings.Contains(h.f.Edits[0].HTML, "2 subtitles") || strings.Contains(h.f.Edits[0].HTML, "• C") {
		t.Fatalf("old burst not finalized before the new one: %+v", h.f.Edits)
	}
	if all, _ := h.s.AllDigestEvents(); len(all) != 1 {
		t.Fatalf("new burst events = %d, want 1", len(all))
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

func TestUrgentEventFoldsInAndPings(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	h.b.Add(ctx, grab("S01E01"))
	h.clock = h.clock.Add(20 * time.Second)
	health := Event{App: "Sonarr", Kind: "Health", Key: "Sonarr/Health", Title: "Indexer down", Immediate: true}
	if err := h.b.Add(ctx, health); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 2 || h.f.Sent[1].ReplyTo != 1 || h.f.Sent[1].Topic != mediaTopic ||
		!strings.Contains(h.f.Sent[1].HTML, "Health issue") || !strings.Contains(h.f.Sent[1].HTML, "Indexer down") {
		t.Fatalf("no ping reply: %+v", h.f.Sent)
	}
	h.b.Flush(ctx)
	if len(h.f.Edits) != 1 || !strings.Contains(h.f.Edits[0].HTML, "Sonarr · Health issue") {
		t.Fatalf("urgent event not folded into the message: %+v", h.f.Edits)
	}
	h.f.FailNext = errors.New("boom")
	if err := h.b.Add(ctx, health); err == nil {
		t.Fatal("want ping send error")
	}
}

func TestUrgentEventStartingBurstPostsOnce(t *testing.T) {
	h := newDH(t)
	e := Event{App: "Sonarr", Kind: "Health", Key: "Sonarr/Health", Title: "Indexer down", Immediate: true}
	if err := h.b.Add(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || h.f.Sent[0].ReplyTo != 0 || !strings.Contains(h.f.Sent[0].HTML, "Indexer down") {
		t.Fatalf("sent = %+v", h.f.Sent)
	}
	h.f.FailNext = errors.New("boom")
	h.clock = h.clock.Add(4 * time.Minute)
	if err := h.b.Add(context.Background(), e); err == nil {
		t.Fatal("want send error for an urgent event")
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
	h2.b.tg = h.f // same chat
	h2.clock = h.clock.Add(time.Minute)
	h2.b.Add(ctx, grab("S01E01"))
	if err := h2.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || len(h.f.Edits) != 1 || h.f.Edits[0].MsgID != 1 || !strings.Contains(h.f.Edits[0].HTML, "2 events") {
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
	if all, _ := h.s.AllDigestEvents(); len(all) != 0 {
		t.Fatalf("not closed after edit: %v", all)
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

func TestLegacyPerKindMessagesAreDropped(t *testing.T) {
	h := newDH(t)
	ctx := context.Background()
	// State left by v0.1.2 (one live message per app+kind).
	h.s.SaveDigestMessage(store.DigestMessage{Key: "Sonarr/Grab", MsgID: 99, FirstAt: h.clock, LastAt: h.clock})
	h.s.AddDigestEvent(store.DigestEvent{Key: "Sonarr/Grab", App: "Sonarr", Kind: "Grab", Body: []byte(`{"App":"Sonarr","Kind":"Grab","Key":"Sonarr/Grab","Title":"X"}`), ReceivedAt: h.clock})
	if err := h.b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.f.Sent) != 1 || len(h.f.Edits) != 0 {
		t.Fatalf("sent = %+v edits = %+v", h.f.Sent, h.f.Edits)
	}
	m, _ := h.s.DigestMessages()
	if _, ok := m["Sonarr/Grab"]; ok || len(m) != 1 {
		t.Fatalf("messages = %+v", m)
	}
}

func TestDigestRenderTruncates(t *testing.T) {
	var evs []Event
	for i := 0; i < 300; i++ {
		evs = append(evs, sub(fmt.Sprintf("Фильм <%d> & %s", i, strings.Repeat("x", 40)), "en"))
	}
	out := RenderBurst(evs, h0, h0, nyc)
	if n := utf8.RuneCountInString(out); n > 4096 {
		t.Fatalf("len %d > 4096", n)
	}
	if !strings.Contains(out, "…and ") || !strings.Contains(out, "&lt;") {
		t.Fatalf("missing truncation or escaping: %.200q", out)
	}
	if !strings.HasPrefix(out, "🎬 Media · 300 events · 20:38–20:38\n<b>Bazarr · 300 subtitles</b>") {
		t.Fatalf("header: %.120q", out)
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
