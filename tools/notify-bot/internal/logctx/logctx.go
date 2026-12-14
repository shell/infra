// Package logctx builds the Loki log snippet and Grafana Explore link for a
// new alert thread.
package logctx

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/alerts"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/render"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
)

const (
	lineLimit   = 15
	lineRunes   = 200
	maxMessage  = 4096
	windowAfter = time.Minute
	windowPrior = 5 * time.Minute
)

// first returns the firing alert with the earliest StartsAt (ties by fingerprint).
func first(t *store.Thread) (store.AlertState, bool) {
	var best store.AlertState
	found := false
	for _, a := range t.Alerts {
		if a.Resolved {
			continue
		}
		if !found || a.StartsAt.Before(best.StartsAt) ||
			(a.StartsAt.Equal(best.StartsAt) && a.Fingerprint < best.Fingerprint) {
			best, found = a, true
		}
	}
	return best, found
}

// Query returns the LogQL query for the thread, or "" if none applies.
func Query(t *store.Thread, hostsByIP map[string]string) string {
	a, ok := first(t)
	if !ok {
		return ""
	}
	if q := a.Annotations["logs"]; q != "" {
		return q
	}
	if h := render.Host(a.Labels, hostsByIP); h != "" {
		return fmt.Sprintf(`{host=%q, level=~"emerg|alert|crit|err|warning"}`, h)
	}
	return ""
}

func window(a store.AlertState) (time.Time, time.Time) {
	return a.StartsAt.Add(-windowPrior), a.StartsAt.Add(windowAfter)
}

// New returns the async log-snippet builder.
func New(cfg *config.Config, hc *http.Client) alerts.ContextFunc {
	return func(ctx context.Context, t *store.Thread) string {
		q := Query(t, cfg.HostsByIP)
		if q == "" {
			return ""
		}
		a, _ := first(t)
		from, to := window(a)
		lines, err := fetch(ctx, hc, cfg.LokiURL, q, from, to)
		if err != nil {
			slog.Warn("loki query failed", "err", err)
			return ""
		}
		if len(lines) == 0 {
			return "📜 No logs in window"
		}
		header := "📜 <b>Logs</b>"
		if h := render.Host(a.Labels, cfg.HostsByIP); h != "" {
			header += " · " + render.Esc(h)
		}
		header += fmt.Sprintf(" · %s–%s", from.In(cfg.Location).Format("15:04"), to.In(cfg.Location).Format("15:04"))
		esc := make([]string, len(lines))
		for i, l := range lines {
			esc[i] = render.Esc(render.Clip(l, lineRunes))
		}
		for len(esc) > 0 {
			out := header + "\n<pre>" + strings.Join(esc, "\n") + "</pre>"
			if utf8.RuneCountInString(out) <= maxMessage {
				return out
			}
			esc = esc[1:] // drop oldest
		}
		return header
	}
}

type lokiResp struct {
	Data struct {
		Result []struct {
			Values [][2]string `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

// fetch returns up to lineLimit newest lines, oldest first.
func fetch(ctx context.Context, hc *http.Client, lokiURL, query string, from, to time.Time) ([]string, error) {
	v := url.Values{}
	v.Set("query", query)
	v.Set("start", strconv.FormatInt(from.UnixNano(), 10))
	v.Set("end", strconv.FormatInt(to.UnixNano(), 10))
	v.Set("limit", strconv.Itoa(lineLimit))
	v.Set("direction", "backward")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(lokiURL, "/")+"/loki/api/v1/query_range?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("loki status %d", resp.StatusCode)
	}
	var lr lokiResp
	if err := json.NewDecoder(resp.Body).Decode(&lr); err != nil {
		return nil, err
	}
	type entry struct {
		ts   int64
		line string
	}
	var all []entry
	for _, s := range lr.Data.Result {
		for _, kv := range s.Values {
			ts, _ := strconv.ParseInt(kv[0], 10, 64)
			all = append(all, entry{ts, kv[1]})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].ts < all[j].ts })
	if len(all) > lineLimit {
		all = all[len(all)-lineLimit:]
	}
	out := make([]string, len(all))
	for i, e := range all {
		out[i] = e.line
	}
	return out, nil
}

// Link returns the synchronous Grafana Explore URL builder.
func Link(cfg *config.Config) alerts.LinkFunc {
	return func(t *store.Thread) string {
		if cfg.GrafanaURL == "" {
			return ""
		}
		q := Query(t, cfg.HostsByIP)
		if q == "" {
			return ""
		}
		a, _ := first(t)
		from, to := window(a)
		return ExploreURL(cfg.GrafanaURL, cfg.GrafanaLokiUID, q, from, to)
	}
}

// ExploreURL builds a Grafana Explore link for a Loki query over [from, to].
func ExploreURL(grafanaURL, lokiUID, query string, from, to time.Time) string {
	ds := map[string]string{"type": "loki", "uid": lokiUID}
	pane := map[string]any{
		"a": map[string]any{
			"datasource": lokiUID,
			"queries": []any{map[string]any{
				"refId": "A", "expr": query, "datasource": ds,
			}},
			"range": map[string]string{
				"from": strconv.FormatInt(from.UnixMilli(), 10),
				"to":   strconv.FormatInt(to.UnixMilli(), 10),
			},
		},
	}
	b, _ := json.Marshal(pane)
	return strings.TrimRight(grafanaURL, "/") + "/explore?schemaVersion=1&orgId=1&panes=" + url.QueryEscape(string(b))
}
