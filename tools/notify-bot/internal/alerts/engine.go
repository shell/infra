package alerts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

const (
	reminderEvery  = 30 * time.Minute
	contextTimeout = 10 * time.Second
	// reconcileAbsentFor is how long a thread's firing alerts must be
	// continuously missing from Alertmanager, with no webhook in between,
	// before Reconcile closes it. 3× group_interval: Alertmanager drops a
	// resolved alert at once but sends the resolved webhook only at the
	// group's next flush.
	reconcileAbsentFor = 15 * time.Minute
	// staleNote marks roots closed without a resolved notification: a
	// silence muted it, so the real end time is unknown.
	staleNote = "resolved while silenced · end time approximate"
)

// ContextFunc builds the log-context reply for a new thread. It runs
// asynchronously and may do I/O; "" means no reply.
type ContextFunc func(ctx context.Context, t *store.Thread) (html string)

// LinkFunc returns the Grafana URL for a new thread's root button. It runs
// synchronously and must not do I/O; "" means no button.
type LinkFunc func(t *store.Thread) (grafanaURL string)

// Engine turns Alertmanager payloads into Telegram threads.
type Engine struct {
	store  *store.Store
	tg     tg.Client
	cfg    *config.Config
	ctxFn  ContextFunc
	linkFn LinkFunc
	now    func() time.Time
	wg     sync.WaitGroup
	mu     sync.Mutex
	// absent tracks open threads missing from Alertmanager's list, by
	// thread ID. Guarded by mu; in memory only (a restart resets it).
	absent map[int64]absence
}

// absence is when a thread was first seen missing, and its payload hash then.
type absence struct {
	hash  string
	since time.Time
}

// NewEngine builds an Engine; ctxFn and linkFn may be nil.
func NewEngine(s *store.Store, c tg.Client, cfg *config.Config, ctxFn ContextFunc, linkFn LinkFunc) *Engine {
	return &Engine{store: s, tg: c, cfg: cfg, ctxFn: ctxFn, linkFn: linkFn, now: time.Now, absent: map[int64]absence{}}
}

// Wait blocks until in-flight async context replies finish. The caller must
// stop the HTTP server first so no new Handle call can start one.
func (e *Engine) Wait() { e.wg.Wait() }

func payloadHash(p Payload) string {
	pairs := make([]string, 0, len(p.Alerts))
	for _, a := range p.Alerts {
		pairs = append(pairs, a.Fingerprint+":"+a.Status+":"+a.StartsAt.UTC().Format(time.RFC3339Nano))
	}
	sort.Strings(pairs)
	sum := sha256.Sum256([]byte(strings.Join(pairs, "\n")))
	return hex.EncodeToString(sum[:])
}

func toState(a Alert) store.AlertState {
	return store.AlertState{
		Fingerprint: a.Fingerprint,
		Labels:      a.Labels,
		Annotations: a.Annotations,
		StartsAt:    a.StartsAt,
		EndsAt:      a.EndsAt,
		Resolved:    a.Status == "resolved",
	}
}

func anyFiring(p Payload) bool {
	for _, a := range p.Alerts {
		if a.Status == "firing" {
			return true
		}
	}
	return false
}

// threadFromPayload builds an unsaved thread holding the payload's alerts.
func threadFromPayload(p Payload) *store.Thread {
	t := &store.Thread{
		GroupKey:     p.GroupKey,
		Status:       "open",
		Alerts:       make(map[string]store.AlertState, len(p.Alerts)),
		CommonLabels: p.CommonLabels,
	}
	for _, a := range p.Alerts {
		t.Alerts[a.Fingerprint] = toState(a)
		if t.StartedAt.IsZero() || a.StartsAt.Before(t.StartedAt) {
			t.StartedAt = a.StartsAt
		}
	}
	return t
}

func (e *Engine) render(t *store.Thread) string {
	return RenderRoot(ViewFromThread(t), e.cfg.Location, e.cfg.HostsByIP)
}

// reminderDue reports whether an unacked thread has been quiet long enough
// for a still-firing reply.
func reminderDue(t *store.Thread, now time.Time) bool {
	return t.AckedAt == nil && now.Sub(t.LastNotifiedAt) >= reminderEvery
}

func (e *Engine) reply(ctx context.Context, t *store.Thread, html string) error {
	_, err := e.tg.Send(ctx, tg.Msg{Topic: e.cfg.Topics.Alerts, ReplyTo: t.RootMsgID, HTML: html})
	return err
}

// Handle processes one Alertmanager webhook payload. A non-nil error means
// nothing was persisted and Alertmanager should retry.
func (e *Engine) Handle(ctx context.Context, p Payload) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	hash := payloadHash(p)
	t, err := e.store.OpenThread(p.GroupKey)
	if err != nil {
		return fmt.Errorf("load thread: %w", err)
	}
	now := e.now()

	if t == nil {
		if !anyFiring(p) {
			// A retried closing payload must not post a second notice.
			last, err := e.store.LatestThread(p.GroupKey)
			if err != nil {
				return fmt.Errorf("load latest thread: %w", err)
			}
			if last != nil && last.Status == "closed" && last.LastPayloadHash == hash {
				return nil
			}
			return e.standalone(ctx, p)
		}
		return e.open(ctx, p, hash, now)
	}

	if hash == t.LastPayloadHash {
		if !reminderDue(t, now) {
			return nil
		}
		if err := e.reply(ctx, t, ReplyReminder(now.Sub(t.StartedAt))); err != nil {
			return fmt.Errorf("send reminder: %w", err)
		}
		t.LastNotifiedAt = now
		if err := e.store.SaveThread(t); err != nil {
			return fmt.Errorf("save thread: %w", err)
		}
		return nil
	}

	return e.update(ctx, t, p, hash, now)
}

// standalone posts a resolved notice for a group with no open thread.
func (e *Engine) standalone(ctx context.Context, p Payload) error {
	t := threadFromPayload(p)
	t.Status = "closed"
	if _, err := e.tg.Send(ctx, tg.Msg{Topic: e.cfg.Topics.Alerts, HTML: e.render(t)}); err != nil {
		return fmt.Errorf("send standalone resolved: %w", err)
	}
	return nil
}

// open sends a new root, persists the thread, then asynchronously posts the
// context reply.
func (e *Engine) open(ctx context.Context, p Payload, hash string, now time.Time) error {
	t := threadFromPayload(p)
	t.LastPayloadHash = hash
	if e.linkFn != nil {
		t.GrafanaURL = e.linkFn(t)
	}
	id, err := e.tg.Send(ctx, tg.Msg{Topic: e.cfg.Topics.Alerts, HTML: e.render(t), Keyboard: RootKeyboard(t.GrafanaURL)})
	if err != nil {
		return fmt.Errorf("send root: %w", err)
	}
	t.RootMsgID = id
	t.LastNotifiedAt = now
	if err := e.store.SaveThread(t); err != nil {
		return fmt.Errorf("save thread: %w", err)
	}
	if e.ctxFn != nil {
		e.wg.Add(1)
		go e.contextReply(t)
	}
	return nil
}

// contextReply runs detached from the request context. It only sends the
// log reply; it never touches the store or the root message.
func (e *Engine) contextReply(t *store.Thread) {
	defer e.wg.Done()
	ctx, cancel := context.WithTimeout(context.Background(), contextTimeout)
	defer cancel()
	if html := e.ctxFn(ctx, t); html != "" {
		if err := e.reply(ctx, t, html); err != nil {
			slog.Error("send context reply", "thread", t.ID, "err", err)
		}
	}
}

// update applies a changed payload to an open thread.
func (e *Engine) update(ctx context.Context, t *store.Thread, p Payload, hash string, now time.Time) error {
	var newFiring, newResolved []store.AlertState
	firing, refired := 0, 0
	for _, a := range p.Alerts {
		s := toState(a)
		prev, had := t.Alerts[a.Fingerprint]
		if s.Resolved {
			if had && !prev.Resolved {
				newResolved = append(newResolved, s)
			}
			continue
		}
		firing++
		switch {
		case !had || prev.Resolved:
			newFiring = append(newFiring, s)
		case !s.StartsAt.Equal(prev.StartsAt):
			// Still firing in the thread but with a new start: it resolved
			// while a silence muted the notification, then fired again.
			refired++
			newFiring = append(newFiring, s)
		}
	}
	if firing > 0 && refired == firing {
		return e.supersede(ctx, t, p, hash, now)
	}
	closing := !anyFiring(p)
	notified := false

	if len(newFiring) > 0 {
		if err := e.reply(ctx, t, ReplyNewFiring(newFiring, e.cfg.Location, e.cfg.HostsByIP)); err != nil {
			return fmt.Errorf("send new firing: %w", err)
		}
		t.LastNotifiedAt = now
		notified = true
	}
	if closing {
		if err := e.reply(ctx, t, ReplyClosed(now.Sub(t.StartedAt))); err != nil {
			return fmt.Errorf("send closed: %w", err)
		}
		t.LastNotifiedAt = now
	} else if len(newResolved) > 0 {
		if err := e.reply(ctx, t, ReplyResolved(newResolved, e.cfg.Location, e.cfg.HostsByIP)); err != nil {
			return fmt.Errorf("send resolved: %w", err)
		}
		t.LastNotifiedAt = now
		notified = true
	}
	if !closing && !notified && reminderDue(t, now) {
		// The payload changed without news (e.g. resolved alerts aged out);
		// it is still a repeat for reminder purposes.
		if err := e.reply(ctx, t, ReplyReminder(now.Sub(t.StartedAt))); err != nil {
			return fmt.Errorf("send reminder: %w", err)
		}
		t.LastNotifiedAt = now
	}

	for _, a := range p.Alerts {
		t.Alerts[a.Fingerprint] = toState(a)
	}
	for _, a := range newFiring {
		if a.StartsAt.Before(t.StartedAt) {
			t.StartedAt = a.StartsAt
		}
	}
	t.CommonLabels = p.CommonLabels
	t.LastPayloadHash = hash
	if closing {
		t.Status = "closed"
		// Alerts that dropped out of the payload while firing are over too.
		for fp, a := range t.Alerts {
			if !a.Resolved {
				a.Resolved, a.EndsAt = true, now
				t.Alerts[fp] = a
			}
		}
	}
	if err := e.store.SaveThread(t); err != nil {
		return fmt.Errorf("save thread: %w", err)
	}

	if err := e.Refresh(ctx, t); err != nil {
		slog.Error("edit root", "thread", t.ID, "err", err)
	}
	return nil
}

// supersede handles a payload whose firing alerts all re-fired after
// resolving unseen: the old thread is closed as stale and a new one opened.
func (e *Engine) supersede(ctx context.Context, t *store.Thread, p Payload, hash string, now time.Time) error {
	fresh := p
	fresh.Alerts = nil
	for _, a := range p.Alerts {
		prev, had := t.Alerts[a.Fingerprint]
		switch {
		case a.Status == "firing":
			if had && !prev.Resolved {
				// It ended before the new start; that is the best bound known.
				prev.Resolved, prev.EndsAt = true, a.StartsAt
				t.Alerts[a.Fingerprint] = prev
			}
			fresh.Alerts = append(fresh.Alerts, a)
		case had:
			if !prev.Resolved {
				t.Alerts[a.Fingerprint] = toState(a)
			}
		}
	}
	if err := e.closeStale(ctx, t, now); err != nil {
		return err
	}
	slog.Info("thread superseded by re-fire", "thread", t.ID, "group", t.GroupKey)
	return e.open(ctx, fresh, hash, now)
}

// closeStale closes a thread whose alerts resolved without a notification
// reaching the bot, and edits its root to the resolved form with staleNote.
// Only the save can fail; a failed edit is logged.
func (e *Engine) closeStale(ctx context.Context, t *store.Thread, now time.Time) error {
	for fp, a := range t.Alerts {
		if !a.Resolved {
			a.Resolved, a.EndsAt = true, now
			t.Alerts[fp] = a
		}
	}
	t.Status = "closed"
	if err := e.store.SaveThread(t); err != nil {
		return fmt.Errorf("save stale thread: %w", err)
	}
	v := ViewFromThread(t)
	v.Note = staleNote
	if err := e.tg.Edit(ctx, t.RootMsgID, RenderRoot(v, e.cfg.Location, e.cfg.HostsByIP), tg.Keyboard{}); err != nil {
		slog.Error("edit stale root", "thread", t.ID, "err", err)
	}
	return nil
}

// Reconcile closes open threads none of whose firing alerts Alertmanager
// still holds (active, silenced, inhibited or unprocessed), which happens
// when a silence muted the resolved notification. A thread is closed only
// after it has been missing on every call for reconcileAbsentFor with an
// unchanged payload hash, so a normal resolve (alert gone, resolved webhook
// not yet flushed) and an Alertmanager restart never close it. fetch
// returns the fingerprints Alertmanager holds; on a fetch error nothing is
// closed. A thread that received a webhook between the snapshot and the
// check is left alone.
func (e *Engine) Reconcile(ctx context.Context, fetch func(context.Context) (map[string]bool, error)) error {
	snap, err := e.store.OpenThreads()
	if err != nil {
		return fmt.Errorf("list open threads: %w", err)
	}
	if len(snap) == 0 {
		e.Locked(func() error { clear(e.absent); return nil })
		return nil
	}
	active, err := fetch(ctx)
	if err != nil {
		return fmt.Errorf("list alertmanager alerts: %w", err)
	}
	return e.Locked(func() error {
		now := e.now()
		seen := make(map[int64]bool, len(snap))
		for _, s := range snap {
			seen[s.ID] = true
			t, err := e.store.ThreadByID(s.ID)
			if err != nil {
				return fmt.Errorf("load thread: %w", err)
			}
			if t == nil || t.Status != "open" || t.LastPayloadHash != s.LastPayloadHash || anyActive(t, active) {
				delete(e.absent, s.ID)
				continue
			}
			ab, ok := e.absent[t.ID]
			if !ok || ab.hash != t.LastPayloadHash {
				e.absent[t.ID] = absence{hash: t.LastPayloadHash, since: now}
				continue
			}
			if now.Sub(ab.since) < reconcileAbsentFor {
				continue
			}
			delete(e.absent, t.ID)
			if err := e.closeStale(ctx, t, now); err != nil {
				return err
			}
			slog.Info("closed thread gone from alertmanager", "thread", t.ID, "group", t.GroupKey, "absent_since", ab.since)
		}
		// Threads closed by a webhook since the last call.
		for id := range e.absent {
			if !seen[id] {
				delete(e.absent, id)
			}
		}
		return nil
	})
}

func anyActive(t *store.Thread, active map[string]bool) bool {
	for fp, a := range t.Alerts {
		if !a.Resolved && active[fp] {
			return true
		}
	}
	return false
}

// Locked runs fn while holding the engine's thread lock, the same lock Handle
// holds throughout. Callers that load, modify and save a thread outside
// Handle (for example Telegram actions) must do so inside fn so a concurrent
// webhook cannot overwrite their update. Refresh does not take the lock; call
// it from inside fn. fn must not call Handle or Locked.
func (e *Engine) Locked(fn func() error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return fn()
}

// Refresh re-renders a thread's root message. Telegram drops the keyboard
// on an edit without reply_markup, so open roots always resend theirs;
// closed roots lose it.
func (e *Engine) Refresh(ctx context.Context, t *store.Thread) error {
	kb := RootKeyboard(t.GrafanaURL)
	if t.Status == "closed" {
		kb = tg.Keyboard{}
	}
	return e.tg.Edit(ctx, t.RootMsgID, e.render(t), kb)
}
