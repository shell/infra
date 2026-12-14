package alerts

import (
	"fmt"
	"sort"
	"time"
	"unicode/utf8"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/render"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/tg"
)

const (
	maxMessage = 4096
	maxTitle   = 512
	maxDesc    = 1024
	maxTarget  = 512
)

func target(a store.AlertState, hosts map[string]string) string {
	return render.Esc(render.Clip(render.Target(a.Labels, hosts), maxTarget))
}

// View is what a root message shows.
type View struct {
	Title, Icon string
	Firing      []store.AlertState
	Resolved    []store.AlertState
	Acked       *time.Time
	Closed      bool
	StartedAt   time.Time
	// Note is an optional italic line at the end (e.g. why it closed).
	Note string
}

func icon(severity string) string {
	switch severity {
	case "critical":
		return "🔴"
	case "warning":
		return "🟠"
	case "info":
		return "🔵"
	}
	return "🔥"
}

func lasted(a store.AlertState) string {
	return render.Duration(a.EndsAt.Sub(a.StartsAt))
}

func desc(a store.AlertState) string { return render.Clip(a.Annotations["description"], maxDesc) }

// RenderRoot builds the root message HTML, at most 4096 runes.
func RenderRoot(v View, loc *time.Location, hosts map[string]string) string {
	var header string
	if v.Closed {
		header = "✅ <b>Resolved: " + render.Esc(render.Clip(v.Title, maxTitle)) + "</b>"
	} else {
		header = v.Icon + " <b>" + render.Esc(render.Clip(v.Title, maxTitle)) + "</b>"
		if len(v.Firing) > 1 {
			header += fmt.Sprintf(" · %d alerts", len(v.Firing))
		}
	}

	var lines []string
	for _, a := range v.Firing {
		l := "\n🖥 <b>" + target(a, hosts) + "</b>"
		if d := desc(a); d != "" {
			l += "\n" + render.Esc(d)
		}
		l += "\n<i>since " + render.When(a.StartsAt, loc) + "</i>"
		lines = append(lines, l)
	}
	for i, a := range v.Resolved {
		l := "✅ <b>" + target(a, hosts) + "</b>"
		if d := desc(a); d != "" {
			l += " · " + render.Esc(d)
		}
		l += " · <i>lasted " + lasted(a) + "</i>"
		if i == 0 && len(v.Firing) > 0 {
			l = "\n" + l
		}
		lines = append(lines, l)
	}
	if len(v.Resolved) > 0 && len(v.Firing) == 0 {
		header += "\n"
	}

	suffix := ""
	if v.Acked != nil {
		suffix = "\n\n👀 acked " + v.Acked.In(loc).Format("15:04")
	}
	if v.Note != "" {
		suffix += "\n\n<i>" + render.Esc(render.Clip(v.Note, maxDesc)) + "</i>"
	}
	return render.Fit(lines, header, maxMessage-utf8.RuneCountInString(suffix)) + suffix
}

// ViewFromThread derives the root view from a stored thread. Alerts are
// ordered by start time then fingerprint so output is deterministic.
func ViewFromThread(t *store.Thread) View {
	all := make([]store.AlertState, 0, len(t.Alerts))
	for _, a := range t.Alerts {
		all = append(all, a)
	}
	sort.Slice(all, func(i, j int) bool {
		if !all[i].StartsAt.Equal(all[j].StartsAt) {
			return all[i].StartsAt.Before(all[j].StartsAt)
		}
		return all[i].Fingerprint < all[j].Fingerprint
	})
	v := View{Acked: t.AckedAt, Closed: t.Status == "closed", StartedAt: t.StartedAt}
	for _, a := range all {
		if a.Resolved {
			v.Resolved = append(v.Resolved, a)
		} else {
			v.Firing = append(v.Firing, a)
		}
	}
	sev := t.CommonLabels["severity"]
	if len(all) > 0 {
		first := all[0]
		v.Title = first.Annotations["summary"]
		if v.Title == "" {
			v.Title = first.Labels["alertname"]
		}
		if s := first.Labels["severity"]; s != "" {
			sev = s
		}
	}
	v.Icon = icon(sev)
	return v
}

// RootKeyboard returns the root message buttons; the Grafana row is omitted
// when grafanaURL is empty.
func RootKeyboard(grafanaURL string) tg.Keyboard {
	kb := tg.Keyboard{{
		{Text: "👀 Ack", Data: "ack"},
		{Text: "🔕 1h", Data: "sil:1h"},
		{Text: "🔕 24h", Data: "sil:24h"},
	}}
	if grafanaURL != "" {
		kb = append(kb, []tg.Button{{Text: "📈 Grafana", URL: grafanaURL}})
	}
	return kb
}

// ReplyNewFiring lists alerts that joined an open thread.
func ReplyNewFiring(as []store.AlertState, loc *time.Location, hosts map[string]string) string {
	lines := make([]string, 0, len(as))
	for _, a := range as {
		l := "🖥 <b>" + target(a, hosts) + "</b>"
		if d := desc(a); d != "" {
			l += " · " + render.Esc(d)
		}
		l += " · <i>since " + render.When(a.StartsAt, loc) + "</i>"
		lines = append(lines, l)
	}
	return render.Fit(lines, fmt.Sprintf("🔴 +%d", len(as)), maxMessage)
}

// ReplyResolved lists alerts that resolved while the thread stays open.
func ReplyResolved(as []store.AlertState, loc *time.Location, hosts map[string]string) string {
	lines := make([]string, 0, len(as))
	for _, a := range as {
		lines = append(lines, "✅ <b>"+target(a, hosts)+"</b> resolved · lasted "+lasted(a))
	}
	if len(lines) == 0 {
		return ""
	}
	return render.Fit(lines[1:], lines[0], maxMessage)
}

// ReplyReminder is the periodic still-firing reply.
func ReplyReminder(since time.Duration) string {
	return "⏰ Still firing · " + render.Duration(since)
}

// ReplyClosed is the final reply when every alert has resolved.
func ReplyClosed(lasted time.Duration) string {
	return "✅ Resolved · lasted " + render.Duration(lasted)
}
