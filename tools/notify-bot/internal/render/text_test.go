package render

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDuration(t *testing.T) {
	cases := map[time.Duration]string{
		30 * time.Second:              "under 1m",
		61 * time.Second:              "1m",
		13*time.Hour + 12*time.Minute: "13h12m",
		2 * time.Hour:                 "2h",
		10 * time.Minute:              "10m",
		-5 * time.Minute:              "under 1m",
		25*time.Hour + 20*time.Second + time.Minute: "25h1m",
	}
	for in, want := range cases {
		if got := Duration(in); got != want {
			t.Errorf("Duration(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestHostResolution(t *testing.T) {
	hosts := map[string]string{"192.168.10.141": "ts-router"}
	cases := []struct {
		labels map[string]string
		want   string
	}{
		{map[string]string{"instance": "192.168.10.141:8888"}, "ts-router"},
		{map[string]string{"nodename": "servarr"}, "servarr"},
		{map[string]string{"host": "h", "hostname": "hn", "nodename": "n"}, "h"},
		{map[string]string{"hostname": "hn", "nodename": "n"}, "hn"},
		{map[string]string{"instance": "10.0.0.1:80"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := Host(c.labels, hosts); got != c.want {
			t.Errorf("Host(%v) = %q, want %q", c.labels, got, c.want)
		}
	}
	if got := Target(map[string]string{"service": "grafana", "instance": "x:1"}, hosts); got != "grafana" {
		t.Errorf("Target service = %q", got)
	}
	if got := Target(map[string]string{"instance": "x:1"}, hosts); got != "x:1" {
		t.Errorf("Target instance = %q", got)
	}
	if got := Target(map[string]string{"instance": "192.168.10.141:1", "service": "s"}, hosts); got != "ts-router" {
		t.Errorf("Target host = %q", got)
	}
}

func TestWhen(t *testing.T) {
	loc, _ := time.LoadLocation("America/New_York")
	ts := time.Date(2026, 12, 11, 2, 47, 0, 0, time.UTC)
	if got := When(ts, loc); got != "Dec 10, 21:47 EST" {
		t.Errorf("When = %q", got)
	}
}

func TestEsc(t *testing.T) {
	if got := Esc(`a<b>&"`); got != "a&lt;b&gt;&amp;&#34;" {
		t.Errorf("Esc = %q", got)
	}
}

func TestFit(t *testing.T) {
	if got := Fit([]string{"a", "b"}, "H", 100); got != "H\na\nb" {
		t.Errorf("no truncation: %q", got)
	}
	lines := make([]string, 50)
	for i := range lines {
		lines[i] = strings.Repeat("Я", 10)
	}
	out := Fit(lines, "H", 100)
	if utf8.RuneCountInString(out) > 100 {
		t.Errorf("too long: %d", utf8.RuneCountInString(out))
	}
	if !strings.HasSuffix(out, "\n…and 45 more") && !strings.Contains(out, "…and ") {
		t.Errorf("missing marker: %q", out)
	}
	// kept + dropped must equal total
	kept := strings.Count(out, strings.Repeat("Я", 10))
	var n int
	idx := strings.LastIndex(out, "…and ")
	if _, err := fmt.Sscanf(out[idx:], "…and %d more", &n); err != nil || kept+n != 50 {
		t.Errorf("kept %d dropped %d (%v) out=%q", kept, n, err, out)
	}
}

func TestClip(t *testing.T) {
	if got := Clip("abc", 3); got != "abc" {
		t.Errorf("no cut: %q", got)
	}
	if got := Clip("Герои🎬xyz", 5); got != "Геро…" {
		t.Errorf("cut: %q", got)
	}
}

func TestFitNeverExceedsMax(t *testing.T) {
	out := Fit([]string{"a"}, strings.Repeat("h", 5000), 100)
	if n := utf8.RuneCountInString(out); n > 100 {
		t.Errorf("len %d", n)
	}
	out = Fit([]string{strings.Repeat("x", 5000)}, "H", 100)
	if n := utf8.RuneCountInString(out); n > 100 {
		t.Errorf("len %d", n)
	}
}
