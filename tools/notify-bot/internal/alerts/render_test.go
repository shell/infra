package alerts

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
)

var (
	nyc, _ = time.LoadLocation("America/New_York")
	hosts  = map[string]string{"192.168.10.141": "ts-router"}
	t0     = time.Date(2026, 12, 11, 2, 47, 0, 0, time.UTC) // Dec 10, 21:47 EST
)

func firing(fp, desc string) store.AlertState {
	return store.AlertState{
		Fingerprint: fp,
		Labels: map[string]string{
			"alertname": "PrometheusTargetMissing", "severity": "critical",
			"instance": "192.168.10.141:8888",
		},
		Annotations: map[string]string{"summary": "Scrape target down", "description": desc},
		StartsAt:    t0,
	}
}

func TestRenderRootFiringMatchesTemplate(t *testing.T) {
	v := View{Title: "Scrape target down", Icon: "🔴", Firing: []store.AlertState{firing("a", "down for 5m")}, StartedAt: t0}
	out := RenderRoot(v, nyc, hosts)
	for _, want := range []string{"🔴 <b>Scrape target down</b>", "🖥 <b>ts-router</b>", "down for 5m", "<i>since Dec 10, 21:47 EST</i>"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "alerts</b>") || strings.Contains(out, "· 1 alerts") {
		t.Errorf("unexpected count for single alert:\n%s", out)
	}
}

func TestRenderRootCountAckedClosed(t *testing.T) {
	v := View{Title: "T", Icon: "🟠", Firing: []store.AlertState{firing("a", ""), firing("b", "")}, StartedAt: t0}
	if out := RenderRoot(v, nyc, hosts); !strings.Contains(out, "<b>T</b> · 2 alerts") {
		t.Errorf("missing count:\n%s", out)
	}
	ack := time.Date(2026, 12, 11, 3, 5, 0, 0, time.UTC)
	v.Acked = &ack
	if out := RenderRoot(v, nyc, hosts); !strings.HasSuffix(out, "👀 acked 22:05") {
		t.Errorf("missing ack suffix:\n%s", out)
	}

	r := firing("a", "gone")
	r.Resolved = true
	r.EndsAt = t0.Add(13*time.Hour + 12*time.Minute)
	v = View{Title: "T", Icon: "🔴", Resolved: []store.AlertState{r}, Closed: true, StartedAt: t0}
	out := RenderRoot(v, nyc, hosts)
	for _, want := range []string{"✅ <b>Resolved: T</b>", "ts-router", "gone", "lasted 13h12m"} {
		if !strings.Contains(out, want) {
			t.Errorf("closed missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "🔴") {
		t.Errorf("closed root should not show severity icon:\n%s", out)
	}
}

func TestRenderEscapesAndTruncates(t *testing.T) {
	a := firing("x", "a <b> & Герои 🎬")
	out := RenderRoot(View{Title: "T <x>", Icon: "🔴", Firing: []store.AlertState{a}, StartedAt: t0}, nyc, hosts)
	if !strings.Contains(out, "&lt;b&gt; &amp; Герои 🎬") || !strings.Contains(out, "T &lt;x&gt;") {
		t.Errorf("not escaped:\n%s", out)
	}

	var many []store.AlertState
	for i := 0; i < 200; i++ {
		s := firing(fmt.Sprint(i), "a <b> & Герои 🎬 "+strings.Repeat("long ", 10))
		s.Labels = map[string]string{"instance": fmt.Sprintf("10.0.0.%d:9100", i)}
		many = append(many, s)
	}
	big := RenderRoot(View{Title: "T", Icon: "🔴", Firing: many, Acked: &t0, StartedAt: t0}, nyc, hosts)
	if !strings.Contains(big, "…and ") || !strings.Contains(big, " more") {
		t.Errorf("no truncation marker")
	}
	if n := utf8.RuneCountInString(big); n > 4096 {
		t.Errorf("too long: %d", n)
	}
	if !strings.HasSuffix(big, "👀 acked 21:47") {
		t.Errorf("ack suffix lost: %q", big[len(big)-40:])
	}
	for _, f := range []func() string{
		func() string { return ReplyNewFiring(many, nyc, hosts) },
		func() string { return ReplyResolved(many, nyc, hosts) },
	} {
		if s := f(); utf8.RuneCountInString(s) > 4096 || !strings.Contains(s, "…and ") {
			t.Errorf("reply not truncated: %d runes", utf8.RuneCountInString(s))
		}
	}
}

func TestCallbackDataUnder64Bytes(t *testing.T) {
	kb := RootKeyboard("https://grafana.example/d/x")
	if len(kb) != 2 || len(kb[0]) != 3 || len(kb[1]) != 1 {
		t.Fatalf("layout: %+v", kb)
	}
	want := []string{"👀 Ack", "🔕 1h", "🔕 24h"}
	for i, b := range kb[0] {
		if b.Text != want[i] || b.URL != "" || len(b.Data) > 64 || b.Data == "" {
			t.Errorf("button %d: %+v", i, b)
		}
	}
	if kb[0][0].Data != "ack" || kb[0][1].Data != "sil:1h" || kb[0][2].Data != "sil:24h" {
		t.Errorf("data: %+v", kb[0])
	}
	if g := kb[1][0]; g.Text != "📈 Grafana" || g.URL != "https://grafana.example/d/x" {
		t.Errorf("grafana: %+v", g)
	}
	if len(RootKeyboard("")) != 1 {
		t.Errorf("grafana row should be omitted")
	}
	if n := len("unsil:" + strings.Repeat("a", 36)); n > 64 {
		t.Errorf("unsil data %d bytes", n)
	}
}

func TestViewFromThread(t *testing.T) {
	r := firing("b", "d2")
	r.Resolved = true
	r.EndsAt = t0.Add(time.Hour)
	th := &store.Thread{
		Status: "open", StartedAt: t0,
		Alerts: map[string]store.AlertState{"a": firing("a", "d1"), "b": r},
	}
	v := ViewFromThread(th)
	if v.Title != "Scrape target down" || v.Icon != "🔴" || len(v.Firing) != 1 || len(v.Resolved) != 1 || v.Closed {
		t.Errorf("view: %+v", v)
	}
	// fallback to alertname, unknown severity
	a := firing("c", "")
	delete(a.Annotations, "summary")
	a.Labels["severity"] = "weird"
	v = ViewFromThread(&store.Thread{Status: "closed", Alerts: map[string]store.AlertState{"c": a}})
	if v.Title != "PrometheusTargetMissing" || v.Icon != "🔥" || !v.Closed {
		t.Errorf("fallback view: %+v", v)
	}
}

func TestReplies(t *testing.T) {
	if got := ReplyReminder(3 * time.Hour); got != "⏰ Still firing · 3h" {
		t.Errorf("reminder %q", got)
	}
	if got := ReplyClosed(13*time.Hour + 12*time.Minute); got != "✅ Resolved · lasted 13h12m" {
		t.Errorf("closed %q", got)
	}
	nf := ReplyNewFiring([]store.AlertState{firing("a", "d <1>")}, nyc, hosts)
	if !strings.Contains(nf, "🔴 +1") || !strings.Contains(nf, "ts-router") || !strings.Contains(nf, "d &lt;1&gt;") {
		t.Errorf("new firing: %q", nf)
	}
	r := firing("a", "")
	r.Resolved, r.EndsAt = true, t0.Add(90*time.Minute)
	if got := ReplyResolved([]store.AlertState{r}, nyc, hosts); !strings.Contains(got, "✅ <b>ts-router</b> resolved · lasted 1h30m") {
		t.Errorf("resolved: %q", got)
	}
}

func TestRenderHugeTitleAndDescription(t *testing.T) {
	huge := strings.Repeat("Щ&", 2500)
	a := firing("x", strings.Repeat("Щ", 5000))
	a.Labels["instance"] = strings.Repeat("i", 5000)
	v := View{Title: huge, Icon: "🔴", Firing: []store.AlertState{a}, StartedAt: t0}
	out := RenderRoot(v, nyc, hosts)
	if n := utf8.RuneCountInString(out); n > 4096 {
		t.Errorf("too long: %d", n)
	}
	if !strings.Contains(out, "Щ&amp;Щ&amp;") || !strings.Contains(out, "…") {
		t.Errorf("clipped content missing")
	}
	if !strings.Contains(out, "<i>since") {
		t.Errorf("alert line dropped")
	}
	for _, s := range []string{ReplyNewFiring([]store.AlertState{a}, nyc, hosts), ReplyResolved([]store.AlertState{a}, nyc, hosts)} {
		if n := utf8.RuneCountInString(s); n > 4096 {
			t.Errorf("reply too long: %d", n)
		}
	}
}
