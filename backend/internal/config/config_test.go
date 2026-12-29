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
	if cfg.Env != "local" || cfg.HTTPAddr != ":8080" || cfg.ExternalDeliveryEnabled || cfg.TestAuthEnabled || cfg.ImportSPBEnabled ||
		cfg.ImportInterval != 3*time.Hour || cfg.ImportHorizonDays != 14 || cfg.DefaultTimeZone.String() != "Europe/Moscow" ||
		cfg.TelegramUpdateMode != "polling" || cfg.PinFormat != "rich" || cfg.MiniAppShortName != "quiz" {
		t.Fatal("unexpected local defaults")
	}
}

func TestParticipantCredentials(t *testing.T) {
	hash := strings.Repeat("a", 32)
	for _, tc := range []struct {
		id, hash string
		valid    bool
	}{
		{"", "", true}, {"123", hash, true}, {"0", hash, false}, {"2147483648", hash, false},
		{"", hash, false}, {"123", "", false}, {"123", "sensitive", false},
	} {
		env := map[string]string{"DATABASE_URL": "postgres://localhost/test", "TELEGRAM_API_ID": tc.id, "TELEGRAM_API_HASH": tc.hash}
		cfg, err := Load(func(key string) string { return env[key] })
		if (err == nil) != tc.valid || err != nil && tc.hash != "" && strings.Contains(err.Error(), tc.hash) {
			t.Fatal("invalid credential handling or secret in diagnostic")
		}
		if tc.valid && (cfg.ExternalDeliveryEnabled || cfg.TelegramAPIHash != tc.hash || tc.id != "" && cfg.TelegramAPIID != 123) {
			t.Fatal("credentials must not enable delivery")
		}
	}
}

func TestConfig(t *testing.T) {
	for _, tc := range []struct {
		name, key, value string
		valid            bool
	}{
		{"production", "HTTP_ADDR", ":9090", true},
		{"missing port", "HTTP_ADDR", "localhost", false},
		{"invalid port", "HTTP_ADDR", ":65536", false},
		{"ephemeral port", "HTTP_ADDR", ":0", false},
		{"invalid host", "HTTP_ADDR", "http://host:8080", false},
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
		{"invalid secret", "TELEGRAM_WEBHOOK_SECRET", "bad/secret", false},
		{"oversized secret", "TELEGRAM_WEBHOOK_SECRET", strings.Repeat("x", 257), false},
		{"token path", "TELEGRAM_BOT_TOKEN", "fake/secret", false},
		{"test recipients", "TEST_CHAT_IDS", "-123", false},
		{"insecure base", "PUBLIC_BASE_URL", "http://example.org", false},
		{"url credentials", "PUBLIC_BASE_URL", "https://secret@example.org", false},
		{"url path", "PUBLIC_BASE_URL", "https://example.org/base", false},
		{"url query", "PUBLIC_BASE_URL", "https://example.org/?secret", false},
		{"url fragment", "PUBLIC_BASE_URL", "https://example.org/#secret", false},
		{"invalid https port", "PUBLIC_BASE_URL", "https://example.org:65536", false},
		{"webhook and polling", "TELEGRAM_UPDATE_MODE", "polling", false},
		{"mode", "TELEGRAM_UPDATE_MODE", "both", false},
		{"pin format", "PIN_FORMAT", "invalid", false},
		{"duration", "IMPORT_INTERVAL", "3", false},
		{"import switch", "IMPORT_SPB_ENABLED", "maybe", false},
		{"zero interval", "IMPORT_INTERVAL", "0s", false},
		{"horizon", "IMPORT_HORIZON_DAYS", "-1", false},
		{"zone", "DEFAULT_TIME_ZONE", "bad/zone", false},
		{"host time zone", "DEFAULT_TIME_ZONE", "Local", false},
		{"delivery", "EXTERNAL_DELIVERY_ENABLED", "maybe", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"APP_ENV":                 "production",
				"DATABASE_URL":            "postgres://user:fake-secret@db/quizbot?sslmode=verify-full",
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
			if tc.valid && !cfg.ImportSPBEnabled {
				t.Error("production should include the Saint Petersburg feeds")
			}
		})
	}
}

func TestWebhookAndTestDelivery(t *testing.T) {
	env := map[string]string{
		"APP_ENV": "test", "DATABASE_URL": "postgres://localhost/db",
		"TELEGRAM_UPDATE_MODE": "webhook", "PUBLIC_BASE_URL": "https://127.0.0.1:46441/",
		"TELEGRAM_BOT_TOKEN": "4400:synthetic", "TELEGRAM_BOT_USERNAME": "test_bot",
	}
	read := func(k string) string { return env[k] }
	if _, err := Load(read); err == nil {
		t.Fatal("webhook without a secret")
	}
	env["TELEGRAM_WEBHOOK_SECRET"] = "valid_test-secret"
	if _, err := Load(read); err != nil {
		t.Fatal(err)
	}
	env["EXTERNAL_DELIVERY_ENABLED"] = "true"
	for _, invalid := range []string{"", "0", "123", "-1,", "unknown", "-1,-1"} {
		env["TEST_CHAT_IDS"] = invalid
		if _, err := Load(read); err == nil {
			t.Errorf("accepted chat list %q", invalid)
		}
	}
	env["TEST_CHAT_IDS"] = "-4401, -4402"
	cfg, err := Load(read)
	if err != nil || len(cfg.TestChatIDs) != 2 || !cfg.TestChatIDs[-4402] {
		t.Fatalf("valid test groups: %v", err)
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
