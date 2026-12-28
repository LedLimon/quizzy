package config

import (
	"strings"
	"testing"
	"time"
)

func TestLocalDefaults(t *testing.T) {
	cfg, err := Load(func(key string) string {
		if key == "DATABASE_URL" {
			return "postgres://localhost/quizbot"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != "local" || cfg.HTTPAddr != ":8080" || cfg.ExternalDeliveryEnabled || cfg.TestAuthEnabled ||
		cfg.ImportInterval != 3*time.Hour || cfg.ImportHorizonDays != 14 || cfg.DefaultTimeZone.String() != "Europe/Moscow" ||
		cfg.TelegramUpdateMode != "polling" || cfg.PinFormat != "rich" || cfg.MiniAppShortName != "quiz" {
		t.Fatal("unexpected local defaults")
	}
}

func TestConfig(t *testing.T) {
	for _, tc := range []struct {
		name, key, value string
		valid            bool
	}{
		{"production", "HTTP_ADDR", ":9090", true},
		{"unknown profile", "APP_ENV", "prod", false},
		{"test auth in production", "TEST_AUTH_ENABLED", "true", false},
		{"database", "DATABASE_URL", "", false},
		{"invalid URL", "DATABASE_URL", "malformed-secret", false},
		{"empty password", "DATABASE_URL", "postgres://user:@db/quizbot", false},
		{"missing credentials", "DATABASE_URL", "postgres://db/quizbot", false},
		{"placeholder password", "DATABASE_URL", "postgres://user:CHANGE_ME@db/quizbot", false},
		{"disabled TLS", "DATABASE_URL", "postgres://user:fake-secret@db/quizbot?sslmode=disable", false},
		{"overridden password", "DATABASE_URL", "postgres://user:fake-secret@db/quizbot?password=", false},
		{"bot token", "TELEGRAM_BOT_TOKEN", " ", false},
		{"empty bot name", "TELEGRAM_BOT_USERNAME", "@", false},
		{"double prefix", "TELEGRAM_BOT_USERNAME", "@@quiz_bot", false},
		{"bot path", "TELEGRAM_BOT_USERNAME", "quiz_bot/path", false},
		{"app path", "MINI_APP_SHORT_NAME", "quiz/path", false},
		{"app query", "MINI_APP_SHORT_NAME", "quiz?startapp=x", false},
		{"app name too short", "MINI_APP_SHORT_NAME", "ab", false},
		{"app name too long", "MINI_APP_SHORT_NAME", strings.Repeat("q", 31), false},
		{"webhook secret", "TELEGRAM_WEBHOOK_SECRET", "", false},
		{"insecure base", "PUBLIC_BASE_URL", "http://example.org", false},
		{"mode", "TELEGRAM_UPDATE_MODE", "both", false},
		{"pin format", "PIN_FORMAT", "invalid", false},
		{"duration", "IMPORT_INTERVAL", "3", false},
		{"zero interval", "IMPORT_INTERVAL", "0s", false},
		{"horizon", "IMPORT_HORIZON_DAYS", "-1", false},
		{"zone", "DEFAULT_TIME_ZONE", "bad/zone", false},
		{"host time zone", "DEFAULT_TIME_ZONE", "Local", false},
		{"delivery", "EXTERNAL_DELIVERY_ENABLED", "maybe", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"APP_ENV":                 "production",
				"DATABASE_URL":            "postgres://user:fake-secret@db/quizbot",
				"TELEGRAM_BOT_TOKEN":      "fake-secret",
				"TELEGRAM_BOT_USERNAME":   "quizbot",
				"TELEGRAM_UPDATE_MODE":    "webhook",
				"TELEGRAM_WEBHOOK_SECRET": "secret",
				"PUBLIC_BASE_URL":         "https://example.org",
			}
			env[tc.key] = tc.value
			cfg, err := Load(func(k string) string { return env[k] })
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, err=%v", tc.valid, err)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatal("error exposes secret")
			}
			if tc.valid && cfg.HTTPAddr != ":9090" {
				t.Error("HTTP_ADDR ignored")
			}
		})
	}
}

func TestAuthOnlyInTest(t *testing.T) {
	env := map[string]string{"DATABASE_URL": "postgres://localhost/db", "TEST_AUTH_ENABLED": "true"}
	read := func(k string) string { return env[k] }
	if _, err := Load(read); err == nil {
		t.Fatal("test login allowed in local")
	}
	env["APP_ENV"] = "test"
	cfg, err := Load(read)
	if err != nil || !cfg.TestAuthEnabled || cfg.ExternalDeliveryEnabled {
		t.Fatalf("test profile: %v", err)
	}
}
