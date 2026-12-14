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

// Batcher holds non-immediate media events in a fixed window per app+kind and
// posts one digest per key. The mutex is held across sends so no event can
// arrive between reading pending rows and deleting them.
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

// Add sends an Immediate event right away, otherwise persists it for the next
// digest.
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
	return b.store.AddDigestEvent(store.DigestEvent{
		Key: e.Key, App: e.App, Kind: e.Kind, Body: body, ReceivedAt: b.now(),
	})
}

// Flush sends every key whose first event is at least one window old. A failed
// key stays pending; the first error is returned after all keys were tried.
func (b *Batcher) Flush(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	pending, err := b.store.PendingDigests()
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(pending))
	for k := range pending {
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
		rows := pending[key]
		if len(rows) == 0 || now.Before(rows[0].ReceivedAt.Add(b.window)) {
			continue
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
		if len(events) > 0 {
			html := renderSingle(events[0])
			if len(events) > 1 {
				html = RenderDigest(events, rows[0].ReceivedAt, rows[len(rows)-1].ReceivedAt, b.loc)
			}
			if _, err := b.tg.Send(ctx, tg.Msg{Topic: b.topic, HTML: html}); err != nil {
				fail(key, err)
				continue
			}
		}
		if err := b.store.DeleteDigest(key); err != nil {
			fail(key, err)
		}
	}
	return first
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
