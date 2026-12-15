package media

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/render"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

// burstMax caps one live digest message: a burst that never goes quiet for a
// whole window still starts a fresh message after this long.
const burstMax = 30 * time.Minute

// Batcher posts non-immediate media events as one live message per burst of
// the same app+kind: the first event is posted at once, later events of the
// burst are folded into that message by editing it (on the next Flush, which
// throttles edits). A burst ends after DigestWindow without new events, or
// after burstMax. The mutex is held across sends so no event can slip between
// rendering a burst and closing it.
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

// Add sends an Immediate event right away. Any other event is persisted (its
// acceptance only depends on that) and either starts a burst message or marks
// the open one for an edit. Telegram failures here are logged and retried by
// Flush, because the *arr apps do not retry webhooks.
func (b *Batcher) Add(ctx context.Context, e Event) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e.Immediate {
		_, err := b.tg.Send(ctx, tg.Msg{Topic: b.topic, HTML: renderSingle(e)})
		return err
	}
	body, err := json.Marshal(e)
	if err != nil {
		return err
	}
	now := b.now()
	msgs, err := b.store.DigestMessages()
	if err != nil {
		return err
	}
	m, open := msgs[e.Key]
	if open && b.over(m, now) {
		// The previous burst is over but not yet closed by Flush: finish it
		// first so this event starts a new message. If that fails, the event
		// joins the old burst instead of being lost.
		if err := b.finish(ctx, e.Key, m); err != nil {
			slog.Error("digest: closing burst failed", "key", e.Key, "err", err)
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
		if err := b.post(ctx, e.Key); err != nil {
			slog.Error("digest: posting failed, will retry", "key", e.Key, "err", err)
		}
		return nil
	}
	m.LastAt, m.Dirty = now, true
	return b.store.SaveDigestMessage(m)
}

// Flush brings every burst message up to date: posts bursts whose first send
// failed, edits messages that got new events, and closes bursts that are
// over. A failed key stays as it is; the first error is returned after all
// keys were tried.
func (b *Batcher) Flush(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	pending, err := b.store.PendingDigests()
	if err != nil {
		return err
	}
	msgs, err := b.store.DigestMessages()
	if err != nil {
		return err
	}
	keySet := map[string]bool{}
	for k := range pending {
		keySet[k] = true
	}
	for k := range msgs {
		keySet[k] = true
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	now := b.now()
	var first error
	fail := func(key string, err error) {
		slog.Error("digest flush failed", "key", key, "err", err)
		if first == nil {
			first = err
		}
	}
	for _, key := range keys {
		m, open := msgs[key]
		switch {
		case len(pending[key]) == 0:
			// Message without events (should not happen): drop it.
			if err := b.store.DeleteDigest(key); err != nil {
				fail(key, err)
			}
		case !open:
			if err := b.post(ctx, key); err != nil {
				fail(key, err)
			}
		case b.over(m, now):
			if err := b.finish(ctx, key, m); err != nil {
				fail(key, err)
			}
		case m.Dirty:
			if err := b.refresh(ctx, key, m); err != nil {
				fail(key, err)
			}
		}
	}
	return first
}

// over reports whether a burst has ended: quiet for a whole window, or older
// than burstMax.
func (b *Batcher) over(m store.DigestMessage, now time.Time) bool {
	return !now.Before(m.LastAt.Add(b.window)) || !now.Before(m.FirstAt.Add(burstMax))
}

// finish renders a burst one last time if needed, then forgets it.
func (b *Batcher) finish(ctx context.Context, key string, m store.DigestMessage) error {
	if m.Dirty {
		if err := b.refresh(ctx, key, m); err != nil {
			return err
		}
	}
	return b.store.DeleteDigest(key)
}

// post sends the current rendering of a key's burst as a new message and
// records it as the burst's live message.
func (b *Batcher) post(ctx context.Context, key string) error {
	html, first, last, err := b.render(key)
	if err != nil || html == "" {
		return err
	}
	id, err := b.tg.Send(ctx, tg.Msg{Topic: b.topic, HTML: html})
	if err != nil {
		return err
	}
	return b.store.SaveDigestMessage(store.DigestMessage{Key: key, MsgID: id, FirstAt: first, LastAt: last})
}

// refresh edits a burst's live message to show all its events. If the
// message is gone (deleted in Telegram), the burst is posted anew.
func (b *Batcher) refresh(ctx context.Context, key string, m store.DigestMessage) error {
	html, _, _, err := b.render(key)
	if err != nil || html == "" {
		return err
	}
	if err := b.tg.Edit(ctx, m.MsgID, html, nil); err != nil {
		if !strings.Contains(err.Error(), "message to edit not found") {
			return err
		}
		return b.post(ctx, key)
	}
	m.Dirty = false
	return b.store.SaveDigestMessage(m)
}

// render returns the message for a key's stored events and their time span.
func (b *Batcher) render(key string) (html string, first, last time.Time, err error) {
	rows, err := b.store.DigestEvents(key)
	if err != nil || len(rows) == 0 {
		return "", time.Time{}, time.Time{}, err
	}
	events := make([]Event, 0, len(rows))
	for _, r := range rows {
		var e Event
		if err := json.Unmarshal(r.Body, &e); err != nil {
			slog.Error("digest: skipping undecodable event", "key", key, "id", r.ID, "err", err)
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
	return RenderDigest(events, first, last, b.loc), first, last, nil
}

var labels = map[string]string{
	"Grab":                      "Release Grabbed",
	"Download":                  "Imported",
	"Subtitles":                 "Subtitles downloaded",
	"MEDIA_AVAILABLE":           "Now available",
	"MEDIA_PENDING":             "Request pending",
	"MEDIA_APPROVED":            "Request approved",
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
	return "events"
}

// RenderDigest renders events (same app and kind) as one digest message,
// merging events with equal Title into one line.
func RenderDigest(events []Event, first, last time.Time, loc *time.Location) string {
	if len(events) == 0 {
		return ""
	}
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
		if d == "" {
			continue
		}
		dup := false
		for _, x := range l.details {
			if x == d {
				dup = true
				break
			}
		}
		if !dup {
			l.details = append(l.details, d)
		}
	}
	lines := make([]string, 0, len(order))
	for _, l := range order {
		s := "• " + render.Esc(render.Clip(l.title, 512))
		if len(l.details) > 0 {
			s += " — " + render.Esc(strings.Join(l.details, ", "))
		}
		lines = append(lines, s)
	}
	header := fmt.Sprintf("🎬 %s · %d %s · %s–%s", render.Esc(events[0].App), len(events),
		noun(events[0].Kind), first.In(loc).Format("15:04"), last.In(loc).Format("15:04"))
	return render.Fit(lines, header, 4096)
}
