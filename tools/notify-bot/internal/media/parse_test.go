package media

import (
	"os"
	"testing"
)

func load(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParse(t *testing.T) {
	tests := []struct {
		name  string
		file  string
		parse func([]byte) (Event, error)
		want  Event
	}{
		{"sonarr grab range", "sonarr_grab.json", ParseArr, Event{
			App: "Sonarr", Kind: "Grab", Key: "Sonarr/Grab", Title: "Heroes S04E01–E03",
			Detail: "RuTracker.org", Link: "https://sonarr.sf.penk.in"}},
		{"radarr upgrade", "radarr_download.json", ParseArr, Event{
			App: "Radarr", Kind: "Download", Key: "Radarr/Download", Title: "GoodFellas (1990)",
			Detail: "upgraded", Link: "https://radarr.sf.penk.in"}},
		{"arr health", "arr_health.json", ParseArr, Event{
			App: "Sonarr", Kind: "Health", Key: "Sonarr/Health",
			Title:  "Indexer NZBgeek is unavailable due to failures for more than 6 hours",
			Detail: "Warning", Immediate: true}},
		{"arr test", "arr_test.json", ParseArr, Event{
			App: "Radarr", Kind: "Test", Key: "Radarr/Test", Title: "Test notification", Immediate: true}},
		{"bazarr", "bazarr.json", ParseBazarr, Event{
			App: "Bazarr", Kind: "Subtitles", Key: "Bazarr/Subtitles",
			Title: "Spider-Man: Brand New Day (2026)", Detail: "ru"}},
		{"seerr available", "seerr_available.json", ParseSeerr, Event{
			App: "Seerr", Kind: "MEDIA_AVAILABLE", Key: "Seerr/MEDIA_AVAILABLE",
			Title: "Dune: Part Three (2026)", Detail: "Requested by vlad", Immediate: true}},
		{"seerr pending", "seerr_pending.json", ParseSeerr, Event{
			App: "Seerr", Kind: "MEDIA_PENDING", Key: "Seerr/MEDIA_PENDING",
			Title: "Heroes (2006)", Detail: "Requested by anna"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.parse(load(t, tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

func TestArrTitles(t *testing.T) {
	tests := []struct {
		name, body, title, detail string
	}{
		{"single", `{"eventType":"Grab","series":{"title":"Heroes"},"episodes":[{"seasonNumber":1,"episodeNumber":5}],"release":{"indexer":"X"}}`, "Heroes S01E05", "X"},
		{"gap", `{"eventType":"Grab","series":{"title":"Heroes"},"episodes":[{"seasonNumber":1,"episodeNumber":1},{"seasonNumber":1,"episodeNumber":3}]}`, "Heroes S01 (2 episodes)", ""},
		{"multi season", `{"eventType":"Download","series":{"title":"Heroes"},"episodes":[{"seasonNumber":1,"episodeNumber":22},{"seasonNumber":2,"episodeNumber":1}]}`, "Heroes S01 (2 episodes)", "imported"},
		{"unordered range", `{"eventType":"Download","series":{"title":"Heroes"},"episodes":[{"seasonNumber":2,"episodeNumber":2},{"seasonNumber":2,"episodeNumber":1}],"isUpgrade":true}`, "Heroes S02E01–E02", "upgraded"},
		{"health type fallback", `{"eventType":"HealthRestored","message":"ok","type":"RootFolder"}`, "ok", "RootFolder"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseArr([]byte(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != tc.title || got.Detail != tc.detail {
				t.Errorf("got %q/%q want %q/%q", got.Title, got.Detail, tc.title, tc.detail)
			}
		})
	}
}

func TestBazarrNonMatchingIsImmediate(t *testing.T) {
	got, err := ParseBazarr([]byte(`{"title":"Bazarr notification","message":"Provider opensubtitles is throttled","type":"warning"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Event{App: "Bazarr", Kind: "Message", Key: "Bazarr/Message", Title: "Provider opensubtitles is throttled", Immediate: true}
	if got != want {
		t.Errorf("got %+v want %+v", got, want)
	}
}

func TestBazarrLanguages(t *testing.T) {
	for in, want := range map[string]string{"English": "en", "German": "de", "French": "fr", "Spanish": "es", "Ukrainian": "uk", "Klingon": "Klingon"} {
		got, err := ParseBazarr([]byte(`{"message":"X (2020) : ` + in + ` subtitles downloaded from p with a score of 1%."}`))
		if err != nil {
			t.Fatal(err)
		}
		if got.Detail != want {
			t.Errorf("%s: got %q want %q", in, got.Detail, want)
		}
	}
}

func TestSeerrFailedIsImmediate(t *testing.T) {
	got, err := ParseSeerr([]byte(`{"notification_type":"MEDIA_FAILED","subject":"X"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Immediate || got.Detail != "" || got.Link != "" {
		t.Errorf("got %+v", got)
	}
}

func TestErrors(t *testing.T) {
	for name, f := range map[string]func([]byte) (Event, error){"arr": ParseArr, "bazarr": ParseBazarr, "seerr": ParseSeerr} {
		for _, body := range []string{`not json`, `{}`, ``} {
			if _, err := f([]byte(body)); err == nil {
				t.Errorf("%s(%q): expected error", name, body)
			}
		}
	}
}

func TestParseApprise(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want Event
	}{
		"failure is immediate": {
			`{"version":"1.0","title":"SABnzbd: Download Failed","message":"Show.S01E01.1080p - Unpacking failed","type":"failure"}`,
			Event{App: "SABnzbd", Kind: "Download Failed", Key: "SABnzbd/Download Failed", Title: "Show.S01E01.1080p - Unpacking failed", Immediate: true},
		},
		"warning is immediate": {
			`{"title":"Warning","message":"Disk almost full","type":"warning"}`,
			Event{App: "SABnzbd", Kind: "Warning", Key: "SABnzbd/Warning", Title: "Disk almost full", Immediate: true},
		},
		"success is batched": {
			`{"title":"SABnzbd: Job finished","message":"Show.S01E02","type":"success"}`,
			Event{App: "SABnzbd", Kind: "Job finished", Key: "SABnzbd/Job finished", Title: "Show.S01E02"},
		},
		"no title falls back to the type": {
			`{"message":"Queue finished","type":"info"}`,
			Event{App: "SABnzbd", Kind: "Info", Key: "SABnzbd/Info", Title: "Queue finished"},
		},
		"no title or type": {
			`{"message":"hello"}`,
			Event{App: "SABnzbd", Kind: "Message", Key: "SABnzbd/Message", Title: "hello"},
		},
		"type is case-insensitive": {
			`{"title":"Error","message":"x","type":"FAILURE"}`,
			Event{App: "SABnzbd", Kind: "Error", Key: "SABnzbd/Error", Title: "x", Immediate: true},
		},
	} {
		got, err := ParseApprise("SABnzbd", []byte(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != tc.want {
			t.Errorf("%s: got %+v want %+v", name, got, tc.want)
		}
	}
}

func TestParseAppriseErrors(t *testing.T) {
	for _, body := range []string{`not json`, `{}`, ``, `{"title":"only a title"}`} {
		if _, err := ParseApprise("SABnzbd", []byte(body)); err == nil {
			t.Errorf("%q: expected error", body)
		}
	}
}
