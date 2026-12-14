// Package config loads notify-bot's YAML config and environment secrets.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	ChatID int64 `yaml:"chat_id"`
	Topics struct {
		Alerts  int `yaml:"alerts"`
		Media   int `yaml:"media"`
		Reports int `yaml:"reports"`
	} `yaml:"topics"`
	Listen          string            `yaml:"listen"`
	DBPath          string            `yaml:"db_path"`
	Timezone        string            `yaml:"timezone"`
	LokiURL         string            `yaml:"loki_url"`
	AlertmanagerURL string            `yaml:"alertmanager_url"`
	GrafanaURL      string            `yaml:"grafana_url"`
	GrafanaLokiUID  string            `yaml:"grafana_loki_uid"`
	DigestWindow    time.Duration     `yaml:"digest_window"`
	HostsByIP       map[string]string `yaml:"hosts_by_ip"`

	BotToken      string         `yaml:"-"` // env TELEGRAM_BOT_TOKEN
	WebhookSecret string         `yaml:"-"` // env WEBHOOK_SECRET
	Location      *time.Location `yaml:"-"`
}

// Load reads the YAML file at path, applies defaults, and takes secrets from
// getenv (never from the file).
func Load(path string, getenv func(string) string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var c Config
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.DBPath == "" {
		c.DBPath = "/data/notify-bot.db"
	}
	if c.Timezone == "" {
		c.Timezone = "America/New_York"
	}
	if c.DigestWindow == 0 {
		c.DigestWindow = 3 * time.Minute
	}
	if c.Location, err = time.LoadLocation(c.Timezone); err != nil {
		return nil, fmt.Errorf("timezone %q: %w", c.Timezone, err)
	}
	if value := getenv("TELEGRAM_CHAT_ID"); value != "" {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("env TELEGRAM_CHAT_ID must be a nonzero integer")
		}
		c.ChatID = id
	}
	if c.ChatID == 0 {
		return nil, fmt.Errorf("env TELEGRAM_CHAT_ID or chat_id is required")
	}
	for name, id := range map[string]int{"alerts": c.Topics.Alerts, "media": c.Topics.Media, "reports": c.Topics.Reports} {
		if id == 0 {
			return nil, fmt.Errorf("topics.%s is required", name)
		}
	}
	for _, name := range []string{"TELEGRAM_BOT_TOKEN", "WEBHOOK_SECRET"} {
		if getenv(name) == "" {
			return nil, fmt.Errorf("env %s is required", name)
		}
	}
	c.BotToken = getenv("TELEGRAM_BOT_TOKEN")
	c.WebhookSecret = getenv("WEBHOOK_SECRET")
	return &c, nil
}
