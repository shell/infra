package logctx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/config"
	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/store"
)

var t0 = time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)

func thread(labels, ann map[string]string) *store.Thread {
	return &store.Thread{Alerts: map[string]store.AlertState{
		"b": {Fingerprint: "b", Labels: map[string]string{"host": "late"}, StartsAt: t0.Add(time.Hour)},
		"a": {Fingerprint: "a", Labels: labels, Annotations: ann, StartsAt: t0},
		"r": {Fingerprint: "r", Labels: map[string]string{"host": "old"}, StartsAt: t0.Add(-time.Hour), Resolved: true},
	}}
}

func TestQueryPrefersAnnotation(t *testing.T) {
	got := Query(thread(map[string]string{"host": "h1"}, map[string]string{"logs": `{job="x"}`}), nil)
	if got != `{job="x"}` {
		t.Fatalf("got %q", got)
	}
}

func TestQueryFallsBackToHost(t *testing.T) {
	got := Query(thread(map[string]string{"instance": "10.0.0.5:9100"}, nil), map[string]string{"10.0.0.5": "nuc"})
	want := `{host="nuc", level=~"emerg|alert|crit|err|warning"}`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestQueryEmptyWithoutHost(t *testing.T) {
	if got := Query(thread(map[string]string{"alertname": "X"}, nil), nil); got != "" {
		t.Fatalf("got %q", got)
	}
}

func cfgFor(u string) *config.Config {
	loc, _ := time.LoadLocation("America/New_York")
	return &config.Config{LokiURL: u, GrafanaURL: "https://g.example", GrafanaLokiUID: "loki1", Location: loc}
}

func TestContextRendersWindowAndEscapes(t *testing.T) {
	var q url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query()
		if r.URL.Path != "/loki/api/v1/query_range" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[
		 {"stream":{},"values":[["3000","newest"],["1000","<script>alert(1)</script>"]]},
		 {"stream":{},"values":[["2000","middle & more"]]}]}}`))
	}))
	defer srv.Close()
	html := New(cfgFor(srv.URL), srv.Client())(context.Background(), thread(map[string]string{"host": "nuc"}, nil))
	if !strings.Contains(html, "&lt;script&gt;") || strings.Contains(html, "<script>") {
		t.Fatalf("not escaped: %s", html)
	}
	if !strings.HasPrefix(html, "📜 <b>Logs</b> · nuc · 09:55–10:01") {
		t.Fatalf("header: %s", html)
	}
	if i, j := strings.Index(html, "&lt;script"), strings.Index(html, "newest"); i > j {
		t.Fatalf("not oldest first: %s", html)
	}
	if q.Get("start") != strconv.FormatInt(t0.Add(-5*time.Minute).UnixNano(), 10) ||
		q.Get("end") != strconv.FormatInt(t0.Add(time.Minute).UnixNano(), 10) ||
		q.Get("limit") != "15" || q.Get("direction") != "backward" {
		t.Fatalf("query %v", q)
	}
}

func TestContextEmptyAndSize(t *testing.T) {
	long := strings.Repeat("<", 200)
	var vals []string
	for i := 0; i < 15; i++ {
		vals = append(vals, `["`+strconv.Itoa(1000+i)+`","`+long+`"]`)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") == `{empty="1"}` {
			w.Write([]byte(`{"data":{"result":[]}}`))
			return
		}
		w.Write([]byte(`{"data":{"result":[{"values":[` + strings.Join(vals, ",") + `]}]}}`))
	}))
	defer srv.Close()
	fn := New(cfgFor(srv.URL), srv.Client())
	if got := fn(context.Background(), thread(nil, map[string]string{"logs": `{empty="1"}`})); got != "📜 No logs in window" {
		t.Fatalf("got %q", got)
	}
	got := fn(context.Background(), thread(nil, map[string]string{"logs": `{x="1"}`}))
	if n := len([]rune(got)); n > 4096 || !strings.HasSuffix(got, "</pre>") {
		t.Fatalf("size %d / %q", n, got[len(got)-20:])
	}
}

func TestContextLokiDownStillReturnsURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", 500)
	}))
	defer srv.Close()
	cfg := cfgFor(srv.URL)
	th := thread(map[string]string{"host": "nuc"}, nil)
	if got := New(cfg, srv.Client())(context.Background(), th); got != "" {
		t.Fatalf("got %q", got)
	}
	if Link(cfg)(th) == "" {
		t.Fatal("link empty")
	}
	cfg.GrafanaURL = ""
	if Link(cfg)(th) != "" {
		t.Fatal("link should be empty without grafana url")
	}
	if Link(cfgFor(srv.URL))(thread(nil, nil)) != "" {
		t.Fatal("link should be empty without query")
	}
}

func TestExploreURLRoundTrips(t *testing.T) {
	from, to := t0.Add(-5*time.Minute), t0.Add(time.Minute)
	u := ExploreURL("https://g.example", "loki1", `{a="b&c"}`, from, to)
	pu, err := url.Parse(u)
	if err != nil || pu.Path != "/explore" || pu.Query().Get("schemaVersion") != "1" || pu.Query().Get("orgId") != "1" {
		t.Fatalf("url %s %v", u, err)
	}
	var panes map[string]struct {
		Datasource string
		Queries    []struct{ Expr string }
		Range      struct{ From, To string }
	}
	if err := json.Unmarshal([]byte(pu.Query().Get("panes")), &panes); err != nil {
		t.Fatal(err)
	}
	p := panes["a"]
	if p.Datasource != "loki1" || p.Queries[0].Expr != `{a="b&c"}` ||
		p.Range.From != strconv.FormatInt(from.UnixMilli(), 10) || p.Range.To != strconv.FormatInt(to.UnixMilli(), 10) {
		t.Fatalf("pane %+v", p)
	}
}
