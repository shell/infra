package media

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/render"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

// burstMax caps one burst message: a burst that never goes quiet for a whole
// window still starts a fresh message after this long.
const burstMax = 30 * time.Minute

// burstKey names the one live burst message in the store. Rows under other
// keys are per-kind messages left by v0.1.2 and are dropped.
const burstKey = "media"

// Batcher posts all media events as one live message per burst: the first
// event of a burst is posted at once, later events of any app and kind are
// folded into it by editing it (on the next Flush, which throttles edits). A
// burst ends after DigestWindow without new events, or after burstMax; the
// next event then starts a new message. Urgent (Immediate) events that join
// an open burst also get a short reply, because edits do not notify. The
// mutex is held across sends so no event can slip between rendering a burst
// and closing it.
type Batcher struct {
	mu     sync.Mutex
	store  *store.Store
	tg     tg.Client
	topic  int
	window time.Duration
	loc    *time.Location
	now    func() time.Time
}

func NewBatcher(s *store.Store, c tg.Client, cfg *config.Config) *Batcher {
	return &Batcher{
		store:  s,
		tg:     c,
		topic:  cfg.Topics.Media,
		window: cfg.DigestWindow,
		loc:    cfg.Location,
		now:    time.Now,
	}
}

// Add persists e and either starts a burst message or marks the open one for
// an edit. For an ordinary event, Telegram failures are logged and retried by
// Flush (acceptance only depends on the event being stored), because the *arr
// apps do not retry webhooks. For an urgent event a failed post or ping is
// returned.
func (b *Batcher) Add(ctx context.Context, e Event) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	now := b.now()
	m, open, err := b.burst()
	if err != nil {
		return err
	}
	if open && b.over(m, now) {
		// The previous burst is over but Flush has not closed it yet: finish
		// it first so this event starts a new message. If that fails, the
		// event joins the old burst instead of being lost.
		if err := b.finish(ctx, m); err != nil {
			slog.Error("media burst: closing failed", "err", err)
		} else {
			open = false
		}
	}
	if err := b.store.AddDigestEvent(store.DigestEvent{
		Key: e.Key, App: e.App, Kind: e.Kind, Body: body, ReceivedAt: now,
	}); err != nil {
		return err
	}
	if !open {
		if err := b.post(ctx); err != nil {
			if e.Immediate {
				return err
			}
			slog.Error("media burst: posting failed, will retry", "err", err)
		}
		return nil
	}
	m.LastAt, m.Dirty = now, true
	if err := b.store.SaveDigestMessage(m); err != nil {
		return err
	}
	if e.Immediate && !isTest(e.Kind) {
		_, err := b.tg.Send(ctx, tg.Msg{Topic: b.topic, ReplyTo: m.MsgID, HTML: renderSingle(e)})
		return err
	}
	return nil
}

// Flush brings the burst message up to date: posts it if its first send
// failed, edits it if events arrived since, and closes the burst when it is
// over. On failure nothing is lost and the next Flush retries.
func (b *Batcher) Flush(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, open, err := b.burst()
	if err != nil {
		return err
	}
	events, err := b.store.AllDigestEvents()
	if err != nil {
		return err
	}
	switch {
	case len(events) == 0:
		if open { // message without events (should not happen): drop it
			err = b.store.ClearDigests()
		}
	case !open:
		err = b.post(ctx)
	case b.over(m, b.now()):
		err = b.finish(ctx, m)
	case m.Dirty:
		err = b.refresh(ctx, m)
	}
	if err != nil {
		slog.Error("media burst: flush failed", "err", err)
	}
	return err
}

// burst returns the open burst message, dropping per-kind messages left by
// older versions (their events join the current burst).
func (b *Batcher) burst() (store.DigestMessage, bool, error) {
	msgs, err := b.store.DigestMessages()
	if err != nil {
		return store.DigestMessage{}, false, err
	}
	for k := range msgs {
		if k != burstKey {
			if err := b.store.DeleteDigestMessage(k); err != nil {
				return store.DigestMessage{}, false, err
			}
		}
	}
	m, ok := msgs[burstKey]
	return m, ok, nil
}

// over reports whether a burst has ended: quiet for a whole window, or older
// than burstMax.
func (b *Batcher) over(m store.DigestMessage, now time.Time) bool {
	return !now.Before(m.LastAt.Add(b.window)) || !now.Before(m.FirstAt.Add(burstMax))
}

// finish renders the burst one last time if needed, then forgets it.
func (b *Batcher) finish(ctx context.Context, m store.DigestMessage) error {
	if m.Dirty {
		if err := b.refresh(ctx, m); err != nil {
			return err
		}
	}
	return b.store.ClearDigests()
}

// post sends the current rendering of the burst as a new message and records
// it as the burst's live message.
func (b *Batcher) post(ctx context.Context) error {
	html, first, last, err := b.render()
	if err != nil || html == "" {
		return err
	}
	id, err := b.tg.Send(ctx, tg.Msg{Topic: b.topic, HTML: html})
	if err != nil {
		return err
	}
	return b.store.SaveDigestMessage(store.DigestMessage{Key: burstKey, MsgID: id, FirstAt: first, LastAt: last})
}

// refresh edits the burst message to show all its events. If the message is
// gone (deleted in Telegram), the burst is posted anew.
func (b *Batcher) refresh(ctx context.Context, m store.DigestMessage) error {
	html, _, _, err := b.render()
	if err != nil || html == "" {
		return err
	}
	if err := b.tg.Edit(ctx, m.MsgID, html, nil); err != nil {
		if !strings.Contains(err.Error(), "message to edit not found") {
			return err
		}
		return b.post(ctx)
	}
	m.Dirty = false
	return b.store.SaveDigestMessage(m)
}

// render returns the message for the stored events and their time span.
func (b *Batcher) render() (html string, first, last time.Time, err error) {
	rows, err := b.store.AllDigestEvents()
	if err != nil || len(rows) == 0 {
		return "", time.Time{}, time.Time{}, err
	}
	events := make([]Event, 0, len(rows))
	for _, r := range rows {
		var e Event
		if err := json.Unmarshal(r.Body, &e); err != nil {
			slog.Error("media burst: skipping undecodable event", "id", r.ID, "err", err)
			continue
		}
		events = append(events, e)
	}
	first, last = rows[0].ReceivedAt, rows[len(rows)-1].ReceivedAt
	switch len(events) {
	case 0:
		return "", first, last, nil
	case 1:
		return renderSingle(events[0]), first, last, nil
	}
	return RenderBurst(events, first, last, b.loc), first, last, nil
}

func isTest(kind string) bool { return kind == "Test" || kind == "TEST_NOTIFICATION" }

var labels = map[string]string{
	"Grab":                      "Release Grabbed",
	"Download":                  "Imported",
	"Subtitles":                 "Subtitles downloaded",
	"MEDIA_AVAILABLE":           "Now available",
	"MEDIA_PENDING":             "Request pending",
	"MEDIA_APPROVED":            "Request approved",
	"MEDIA_AUTO_APPROVED":       "Request auto-approved",
	"MEDIA_DECLINED":            "Request declined",
	"SeriesAdd":                 "Series added",
	"SeriesDelete":              "Series deleted",
	"EpisodeFileDelete":         "Episode file deleted",
	"MovieAdded":                "Movie added",
	"MovieDelete":               "Movie deleted",
	"MovieFileDelete":           "Movie file deleted",
	"Rename":                    "Renamed",
	"ApplicationUpdate":         "Updated",
	"MEDIA_FAILED":              "Request failed",
	"Health":                    "Health issue",
	"HealthRestored":            "Health restored",
	"ManualInteractionRequired": "Manual interaction required",
	"Test":                      "Test",
	"TEST_NOTIFICATION":         "Test",
}

func label(kind string) string {
	if l, ok := labels[kind]; ok {
		return l
	}
	return kind
}

func renderSingle(e Event) string {
	s := fmt.Sprintf("<b>%s · %s</b>\n%s", render.Esc(e.App), render.Esc(label(e.Kind)), render.Esc(render.Clip(e.Title, 512)))
	if e.Detail != "" {
		s += " · " + render.Esc(render.Clip(e.Detail, 256))
	}
	switch {
	case webURL(e.Link):
		s += fmt.Sprintf("\n<a href=\"%s\">Open</a>", render.Esc(e.Link))
	case e.Link != "":
		// Not an http(s) URL: show it as text, never as a link.
		s += "\n" + render.Esc(render.Clip(e.Link, 256))
	}
	return s
}

// webURL reports whether link is an absolute http or https URL.
func webURL(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Host != "" && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https"))
}

func noun(kind string) string {
	switch kind {
	case "Subtitles":
		return "subtitles"
	case "Grab":
		return "grabbed"
	case "Download":
		return "imported"
	}
	return ""
}

// RenderBurst renders a burst of media events as one message: a header with
// the count and time span, then one section per app+kind in order of first
// appearance. A section with several events lists them, merging events with
// equal Title into one line.
func RenderBurst(events []Event, first, last time.Time, loc *time.Location) string {
	if len(events) == 0 {
		return ""
	}
	type group struct {
		app, kind string
		events    []Event
	}
	var groups []*group
	byKey := map[string]*group{}
	for _, e := range events {
		g := byKey[e.Key]
		if g == nil {
			g = &group{app: e.App, kind: e.Kind}
			byKey[e.Key] = g
			groups = append(groups, g)
		}
		g.events = append(g.events, e)
	}
	var lines []string
	for _, g := range groups {
		if len(g.events) == 1 {
			e := g.events[0]
			s := fmt.Sprintf("<b>%s · %s</b> — %s", render.Esc(e.App), render.Esc(label(e.Kind)), render.Esc(render.Clip(e.Title, 512)))
			if e.Detail != "" {
				s += " · " + render.Esc(render.Clip(e.Detail, 256))
			}
			lines = append(lines, s)
			continue
		}
		if n := noun(g.kind); n != "" {
			lines = append(lines, fmt.Sprintf("<b>%s · %d %s</b>", render.Esc(g.app), len(g.events), n))
		} else {
			lines = append(lines, fmt.Sprintf("<b>%s · %s ×%d</b>", render.Esc(g.app), render.Esc(label(g.kind)), len(g.events)))
		}
		lines = append(lines, itemLines(g.events)...)
	}
	header := fmt.Sprintf("🎬 Media · %d events · %s–%s", len(events),
		first.In(loc).Format("15:04"), last.In(loc).Format("15:04"))
	return render.Fit(lines, header, 4096)
}

// itemLines lists events as "• title — details", merging equal titles.
func itemLines(events []Event) []string {
	type line struct {
		title   string
		details []string
	}
	var order []*line
	byTitle := map[string]*line{}
	for _, e := range events {
		l := byTitle[e.Title]
		if l == nil {
			l = &line{title: e.Title}
			byTitle[e.Title] = l
			order = append(order, l)
		}
		d := render.Clip(e.Detail, 256)
		if d != "" && !slices.Contains(l.details, d) {
			l.details = append(l.details, d)
		}
	}
	out := make([]string, 0, len(order))
	for _, l := range order {
		s := "• " + render.Esc(render.Clip(l.title, 512))
		if len(l.details) > 0 {
			s += " — " + render.Esc(strings.Join(l.details, ", "))
		}
		out = append(out, s)
	}
	return out
}
