// Package render holds text helpers shared by Telegram message builders.
package render

import (
	"fmt"
	"html"
	"net"
	"strings"
	"time"
	"unicode/utf8"
)

// Esc escapes s for Telegram's HTML parse mode.
func Esc(s string) string { return html.EscapeString(s) }

// Duration formats d rounded to the minute: "under 1m", "1m", "13h12m", "2h".
func Duration(d time.Duration) string {
	if d < time.Minute {
		return "under 1m"
	}
	d = d.Round(time.Minute)
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dh%dm", h, m)
	}
}

// When formats t in loc as "Jan 2, 15:04 MST".
func When(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("Jan 2, 15:04 MST")
}

// Fit returns header and lines joined by newlines. If the result exceeds max
// runes, trailing lines are dropped and a final "…and N more" line is added.
func Fit(lines []string, header string, max int) string {
	join := func(n int) string {
		parts := append([]string{header}, lines[:n]...)
		return strings.Join(parts, "\n")
	}
	full := join(len(lines))
	if utf8.RuneCountInString(full) <= max {
		return full
	}
	for n := len(lines) - 1; n >= 0; n-- {
		out := join(n) + fmt.Sprintf("\n…and %d more", len(lines)-n)
		if utf8.RuneCountInString(out) <= max {
			return out
		}
	}
	// Even the header alone is too long: clip as a last resort.
	return Clip(fmt.Sprintf("%s\n…and %d more", header, len(lines)), max)
}

// Clip truncates raw (unescaped) s to at most max runes, ending in "…" when cut.
func Clip(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}

// Host resolves a human host name: host, hostname, nodename, then the IP of
// instance looked up in hostsByIP. Returns "" when nothing matches.
func Host(labels map[string]string, hostsByIP map[string]string) string {
	for _, k := range []string{"host", "hostname", "nodename"} {
		if v := labels[k]; v != "" {
			return v
		}
	}
	if inst := labels["instance"]; inst != "" {
		ip := inst
		if h, _, err := net.SplitHostPort(inst); err == nil {
			ip = h
		}
		return hostsByIP[ip]
	}
	return ""
}

// Target is the most specific "where": Host, then service, then instance.
func Target(labels map[string]string, hostsByIP map[string]string) string {
	if h := Host(labels, hostsByIP); h != "" {
		return h
	}
	if s := labels["service"]; s != "" {
		return s
	}
	return labels["instance"]
}
