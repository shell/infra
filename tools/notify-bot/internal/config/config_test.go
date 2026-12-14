package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

var okEnv = map[string]string{"TELEGRAM_BOT_TOKEN": "tok", "WEBHOOK_SECRET": "sec"}

const okYAML = "chat_id: -100123\ntopics:\n  alerts: 1\n  media: 2\n  reports: 3\n"

func TestLoadDefaults(t *testing.T) {
	c, err := Load(write(t, okYAML), env(okEnv))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8080" || c.DigestWindow != 3*time.Minute ||
		c.Location.String() != "America/New_York" || c.DBPath != "/data/notify-bot.db" {
		t.Fatalf("bad defaults: %+v", c)
	}
	if c.BotToken != "tok" || c.WebhookSecret != "sec" || c.ChatID != -100123 {
		t.Fatalf("bad fields: %+v", c)
	}
}

func TestLoadRequiresSecrets(t *testing.T) {
	for _, name := range []string{"TELEGRAM_BOT_TOKEN", "WEBHOOK_SECRET"} {
		e := map[string]string{"TELEGRAM_BOT_TOKEN": "tok", "WEBHOOK_SECRET": "sec"}
		delete(e, name)
		_, err := Load(write(t, okYAML), env(e))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}

func TestLoadRequiresChatAndTopics(t *testing.T) {
	bad := []string{
		"chat_id: 0\ntopics:\n  alerts: 1\n  media: 2\n  reports: 3\n",
		"chat_id: 1\ntopics:\n  alerts: 0\n  media: 2\n  reports: 3\n",
		"chat_id: 1\ntopics:\n  alerts: 1\n  media: 0\n  reports: 3\n",
		"chat_id: 1\ntopics:\n  alerts: 1\n  media: 2\n  reports: 0\n",
	}
	for _, y := range bad {
		if _, err := Load(write(t, y), env(okEnv)); err == nil {
			t.Fatalf("expected error for %q", y)
		}
	}
}

func TestLoadChatIDFromEnvironment(t *testing.T) {
	for _, value := range []string{"-1009876543210", "0", "invalid", "9223372036854775808"} {
		t.Run(value, func(t *testing.T) {
			e := env(map[string]string{
				"TELEGRAM_BOT_TOKEN": "tok",
				"WEBHOOK_SECRET":     "sec",
				"TELEGRAM_CHAT_ID":   value,
			})
			c, err := Load(write(t, okYAML), e)
			if value == "-1009876543210" {
				if err != nil || c.ChatID != -1009876543210 {
					t.Fatalf("expected the environment chat ID, got config %v, error %v", c, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "TELEGRAM_CHAT_ID") {
				t.Fatalf("expected an invalid environment chat ID error, got %v", err)
			}
		})
	}
}
