// Package actions maps Telegram button presses and emoji reactions on alert
// roots to Ack and to Alertmanager silences.
package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/alerts"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/render"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

// Silencer creates and expires Alertmanager silences.
type Silencer interface {
	Create(ctx context.Context, matchers map[string]string, d time.Duration, comment string) (id string, err error)
	Expire(ctx context.Context, id string) error
}

// AlertLister lists the alerts Alertmanager currently holds.
type AlertLister interface {
	// ActiveFingerprints returns the fingerprints of every alert that is
	// active, silenced, inhibited or unprocessed.
	ActiveFingerprints(ctx context.Context) (map[string]bool, error)
}

// AM is a client for the Alertmanager v2 API.
type AM struct {
	base string
	hc   *http.Client
}

var (
	_ Silencer    = (*AM)(nil)
	_ AlertLister = (*AM)(nil)
)

// NewAM returns a client for the Alertmanager v2 API at baseURL.
func NewAM(baseURL string, hc *http.Client) *AM {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &AM{base: strings.TrimRight(baseURL, "/"), hc: hc}
}

type matcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"isRegex"`
	IsEqual bool   `json:"isEqual"`
}

func (a *AM) do(req *http.Request) ([]byte, error) {
	resp, err := a.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("alertmanager: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	return b, nil
}

func (a *AM) Create(ctx context.Context, matchers map[string]string, d time.Duration, comment string) (string, error) {
	ms := make([]matcher, 0, len(matchers))
	for k, v := range matchers {
		ms = append(ms, matcher{Name: k, Value: v, IsEqual: true})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].Name < ms[j].Name })
	now := time.Now().UTC()
	body, err := json.Marshal(map[string]any{
		"matchers":  ms,
		"startsAt":  now.Format(time.RFC3339),
		"endsAt":    now.Add(d).Format(time.RFC3339),
		"createdBy": "notify-bot",
		"comment":   comment,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/api/v2/silences", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	b, err := a.do(req)
	if err != nil {
		return "", err
	}
	var out struct {
		SilenceID string `json:"silenceID"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.SilenceID == "" {
		return "", fmt.Errorf("alertmanager: bad create response %q", b)
	}
	return out.SilenceID, nil
}

func (a *AM) Expire(ctx context.Context, id string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, a.base+"/api/v2/silence/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	_, err = a.do(req)
	return err
}

func (a *AM) ActiveFingerprints(ctx context.Context) (map[string]bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		a.base+"/api/v2/alerts?active=true&silenced=true&inhibited=true&unprocessed=true", nil)
	if err != nil {
		return nil, err
	}
	b, err := a.do(req)
	if err != nil {
		return nil, err
	}
	var list []struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("alertmanager: bad alerts response: %w", err)
	}
	out := make(map[string]bool, len(list))
	for _, x := range list {
		out[x.Fingerprint] = true
	}
	return out, nil
}

// messageLink returns the t.me link to a message in a supergroup, or "" for
// chats that have no such link.
func messageLink(chatID int64, msgID int) string {
	internal, ok := strings.CutPrefix(strconv.FormatInt(chatID, 10), "-100")
	if !ok || internal == "" {
		return ""
	}
	return fmt.Sprintf("https://t.me/c/%s/%d", internal, msgID)
}

// Handler processes callbacks and reactions.
type Handler struct {
	s   *store.Store
	tg  tg.Client
	eng *alerts.Engine
	sil Silencer
	cfg *config.Config
	now func() time.Time
}

func NewHandler(s *store.Store, c tg.Client, e *alerts.Engine, sil Silencer, cfg *config.Config) *Handler {
	return &Handler{s: s, tg: c, eng: e, sil: sil, cfg: cfg, now: time.Now}
}

// Run handles updates sequentially until ctx is done or updates closes.
func (h *Handler) Run(ctx context.Context, updates <-chan tg.Update) {
	for {
		select {
		case <-ctx.Done():
			return
		case u, ok := <-updates:
			if !ok {
				return
			}
			if u.ChatID != h.cfg.ChatID {
				continue
			}
			switch {
			case u.Callback != nil:
				h.callback(ctx, u.Callback)
			case u.Reaction != nil:
				h.reaction(ctx, u.Reaction)
			}
		}
	}
}

func (h *Handler) answer(ctx context.Context, cb *tg.Callback, text string) {
	if err := h.tg.AnswerCallback(ctx, cb.ID, text); err != nil {
		slog.Error("answer callback", "err", err)
	}
}

func (h *Handler) fail(ctx context.Context, cb *tg.Callback, what string, err error) {
	slog.Error(what, "err", err)
	h.answer(ctx, cb, render.Clip("Failed: "+err.Error(), 200))
}

func (h *Handler) callback(ctx context.Context, cb *tg.Callback) {
	if id, ok := strings.CutPrefix(cb.Data, "unsil:"); ok && id != "" {
		h.unsilence(ctx, cb, id)
		return
	}
	var act string
	var d time.Duration
	switch cb.Data {
	case "ack":
		act = "ack"
	case "sil:1h":
		act, d = "sil", time.Hour
	case "sil:24h":
		act, d = "sil", 24*time.Hour
	default:
		h.answer(ctx, cb, "Unknown action")
		return
	}
	var text string
	var known bool
	err := h.eng.Locked(func() error {
		t, err := h.s.ThreadByRoot(cb.MessageID)
		if err != nil || t == nil {
			return err
		}
		known = true
		if t.Status == "closed" {
			text = "Already resolved"
			return nil
		}
		if act == "ack" {
			text, err = h.ack(ctx, t)
		} else {
			text, err = h.silence(ctx, t, d, cb.From)
		}
		return err
	})
	switch {
	case err != nil:
		h.fail(ctx, cb, act, err)
	case !known:
		h.answer(ctx, cb, "Unknown alert")
	default:
		h.answer(ctx, cb, text)
	}
}

func (h *Handler) reaction(ctx context.Context, r *tg.Reaction) {
	var ack, sil bool
	for _, e := range r.Added {
		switch e {
		case "👀":
			ack = true
		case "😴":
			sil = true
		}
	}
	if !ack && !sil {
		return
	}
	err := h.eng.Locked(func() error {
		t, err := h.s.ThreadByRoot(r.MessageID)
		if err != nil || t == nil || t.Status == "closed" {
			return err
		}
		if ack {
			_, err = h.ack(ctx, t)
		} else {
			_, err = h.silence(ctx, t, 24*time.Hour, r.From)
		}
		return err
	})
	if err != nil {
		slog.Error("reaction action", "err", err)
	}
}

func (h *Handler) ack(ctx context.Context, t *store.Thread) (string, error) {
	if t.AckedAt != nil {
		// A previous Refresh may have failed after the save; re-render.
		if err := h.eng.Refresh(ctx, t); err != nil {
			return "", err
		}
		return "Already acked", nil
	}
	now := h.now()
	t.AckedAt = &now
	if err := h.s.SaveThread(t); err != nil {
		return "", err
	}
	if err := h.eng.Refresh(ctx, t); err != nil {
		return "", err
	}
	return "Acked", nil
}

func (h *Handler) silence(ctx context.Context, t *store.Thread, d time.Duration, from string) (string, error) {
	if len(t.CommonLabels) == 0 {
		return "Nothing to match", nil
	}
	comment := "Silenced from Telegram by " + from
	if l := messageLink(h.cfg.ChatID, t.RootMsgID); l != "" {
		comment += " · " + l
	}
	id, err := h.sil.Create(ctx, t.CommonLabels, d, comment)
	if err != nil {
		return "", err
	}
	until := h.now().Add(d)
	if err := h.s.AddSilence(t.ID, id, until); err != nil {
		h.rollback(ctx, id)
		return "", err
	}
	_, err = h.tg.Send(ctx, tg.Msg{
		Topic:    h.cfg.Topics.Alerts,
		ReplyTo:  t.RootMsgID,
		HTML:     "🔕 Silenced until " + render.When(until, h.cfg.Location),
		Keyboard: tg.Keyboard{{{Text: "🔔 Unsilence", Data: "unsil:" + id}}},
	})
	if err != nil {
		h.rollback(ctx, id)
		return "", err
	}
	return "Silenced " + strings.TrimSuffix(d.String(), "0m0s"), nil
}

// rollback expires a silence whose bookkeeping failed and drops its row, so
// no silence exists that the user was told failed.
func (h *Handler) rollback(ctx context.Context, id string) {
	if err := h.sil.Expire(ctx, id); err != nil {
		slog.Error("rollback silence", "id", id, "err", err)
	}
	if err := h.s.RemoveSilence(id); err != nil {
		slog.Error("rollback silence row", "id", id, "err", err)
	}
}

func (h *Handler) unsilence(ctx context.Context, cb *tg.Callback, id string) {
	if err := h.sil.Expire(ctx, id); err != nil {
		h.fail(ctx, cb, "expire silence", err)
		return
	}
	if err := h.s.RemoveSilence(id); err != nil {
		h.fail(ctx, cb, "remove silence", err)
		return
	}
	if err := h.tg.Edit(ctx, cb.MessageID, "🔔 Unsilenced", tg.Keyboard{}); err != nil {
		h.fail(ctx, cb, "edit silence reply", err)
		return
	}
	h.answer(ctx, cb, "Unsilenced")
}
