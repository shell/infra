// Package media turns Sonarr/Radarr, Bazarr and Seerr webhook bodies into a
// common Event for the digest batcher.
package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"git.sf.penk.in/vlad/infra/tools/notify-bot/internal/render"
)

// Event is a normalized media notification.
type Event struct {
	App       string // "Sonarr", "Radarr", "Bazarr", "Seerr"
	Kind      string // "Grab", "Download", "Subtitles", "MEDIA_AVAILABLE", ...
	Key       string // App + "/" + Kind
	Title     string
	Detail    string
	Link      string
	Immediate bool
}

func newEvent(app, kind string) Event {
	return Event{App: app, Kind: kind, Key: app + "/" + kind}
}

type arrPayload struct {
	EventType      string `json:"eventType"`
	InstanceName   string `json:"instanceName"`
	ApplicationURL string `json:"applicationUrl"`
	IsUpgrade      bool   `json:"isUpgrade"`
	Level          string `json:"level"`
	Message        string `json:"message"`
	Type           string `json:"type"`
	Series         *struct {
		Title string `json:"title"`
	} `json:"series"`
	Episodes []struct {
		SeasonNumber  int `json:"seasonNumber"`
		EpisodeNumber int `json:"episodeNumber"`
	} `json:"episodes"`
	Movie *struct {
		Title string `json:"title"`
		Year  int    `json:"year"`
	} `json:"movie"`
	Release *struct {
		Indexer string `json:"indexer"`
	} `json:"release"`
}

// ParseArr parses a Sonarr or Radarr webhook body.
func ParseArr(body []byte) (Event, error) {
	var p arrPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return Event{}, fmt.Errorf("arr payload: %w", err)
	}
	if p.EventType == "" {
		return Event{}, errors.New("arr payload: missing eventType")
	}
	app := p.InstanceName
	if app == "" {
		switch {
		case p.Series != nil:
			app = "Sonarr"
		case p.Movie != nil:
			app = "Radarr"
		default:
			app = "Arr"
		}
	}
	e := newEvent(app, p.EventType)
	e.Link = p.ApplicationURL

	switch p.EventType {
	case "Test":
		e.Title = "Test notification"
		e.Immediate = true
	case "Health", "HealthRestored", "ManualInteractionRequired":
		e.Title = p.Message
		e.Detail = p.Level
		if e.Detail == "" {
			e.Detail = p.Type
		}
		e.Immediate = true
	default:
		switch {
		case p.Series != nil:
			e.Title = seriesTitle(p)
		case p.Movie != nil:
			e.Title = fmt.Sprintf("%s (%d)", p.Movie.Title, p.Movie.Year)
		default:
			e.Title = p.Message
		}
		switch p.EventType {
		case "Grab":
			if p.Release != nil {
				e.Detail = p.Release.Indexer
			}
		case "Download":
			e.Detail = "imported"
			if p.IsUpgrade {
				e.Detail = "upgraded"
			}
		}
	}
	return e, nil
}

func seriesTitle(p arrPayload) string {
	title := p.Series.Title
	eps := p.Episodes
	if len(eps) == 0 {
		return title
	}
	sort.Slice(eps, func(i, j int) bool {
		if eps[i].SeasonNumber != eps[j].SeasonNumber {
			return eps[i].SeasonNumber < eps[j].SeasonNumber
		}
		return eps[i].EpisodeNumber < eps[j].EpisodeNumber
	})
	first, last := eps[0], eps[len(eps)-1]
	if len(eps) == 1 {
		return fmt.Sprintf("%s S%02dE%02d", title, first.SeasonNumber, first.EpisodeNumber)
	}
	contiguous := first.SeasonNumber == last.SeasonNumber &&
		last.EpisodeNumber-first.EpisodeNumber == len(eps)-1
	if contiguous {
		for i := 1; i < len(eps); i++ {
			if eps[i].EpisodeNumber != eps[i-1].EpisodeNumber+1 {
				contiguous = false
				break
			}
		}
	}
	if contiguous {
		return fmt.Sprintf("%s S%02dE%02d–E%02d", title, first.SeasonNumber, first.EpisodeNumber, last.EpisodeNumber)
	}
	return fmt.Sprintf("%s S%02d (%d episodes)", title, first.SeasonNumber, len(eps))
}

var bazarrSubtitles = regexp.MustCompile(`^(.+?) : (\S+) subtitles downloaded from (\S+)`)

var languageCodes = map[string]string{
	"English":   "en",
	"Russian":   "ru",
	"German":    "de",
	"French":    "fr",
	"Spanish":   "es",
	"Ukrainian": "uk",
}

// ParseBazarr parses an Apprise json:// body posted by Bazarr.
func ParseBazarr(body []byte) (Event, error) {
	var p struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return Event{}, fmt.Errorf("bazarr payload: %w", err)
	}
	if p.Message == "" {
		return Event{}, errors.New("bazarr payload: missing message")
	}
	if m := bazarrSubtitles.FindStringSubmatch(p.Message); m != nil {
		e := newEvent("Bazarr", "Subtitles")
		e.Title = m[1]
		e.Detail = m[2]
		if code, ok := languageCodes[m[2]]; ok {
			e.Detail = code
		}
		return e, nil
	}
	e := newEvent("Bazarr", "Message")
	e.Title = p.Message
	e.Immediate = true
	return e, nil
}

// ParseSeerr parses a Seerr (Overseerr-compatible) webhook body.
func ParseSeerr(body []byte) (Event, error) {
	var p struct {
		NotificationType string `json:"notification_type"`
		Subject          string `json:"subject"`
		Request          *struct {
			RequestedByUsername string `json:"requestedBy_username"`
		} `json:"request"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return Event{}, fmt.Errorf("seerr payload: %w", err)
	}
	if p.NotificationType == "" {
		return Event{}, errors.New("seerr payload: missing notification_type")
	}
	e := newEvent("Seerr", p.NotificationType)
	e.Title = p.Subject
	if p.Request != nil && p.Request.RequestedByUsername != "" {
		e.Detail = "Requested by " + p.Request.RequestedByUsername
	}
	switch p.NotificationType {
	case "MEDIA_AVAILABLE", "MEDIA_FAILED", "TEST_NOTIFICATION":
		e.Immediate = true
	}
	return e, nil
}

// ParseApprise parses an Apprise json:// body ({"title","message","type"})
// from app, e.g. SABnzbd. The title (minus an "<app>: " prefix) is the kind,
// so each notification type gets its own digest; failure and warning types
// are sent immediately.
func ParseApprise(app string, body []byte) (Event, error) {
	var p struct {
		Title   string `json:"title"`
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return Event{}, fmt.Errorf("apprise payload: %w", err)
	}
	if p.Message == "" {
		return Event{}, errors.New("apprise payload: missing message")
	}
	typ := strings.ToLower(strings.TrimSpace(p.Type))
	kind := strings.TrimSpace(p.Title)
	if prefix := app + ":"; len(kind) >= len(prefix) && strings.EqualFold(kind[:len(prefix)], prefix) {
		kind = strings.TrimSpace(kind[len(prefix):])
	}
	if kind == "" && typ != "" {
		kind = strings.ToUpper(typ[:1]) + typ[1:]
	}
	if kind == "" {
		kind = "Message"
	}
	e := newEvent(app, render.Clip(kind, 64))
	e.Title = p.Message
	e.Immediate = typ == "failure" || typ == "warning"
	return e, nil
}
