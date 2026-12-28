package config

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	botUsername  = regexp.MustCompile(`^@?\w{1,32}$`)
	appShortName = regexp.MustCompile(`^\w{3,30}$`)
)

type Config struct {
	Env                     string
	HTTPAddr                string
	DatabaseURL             string
	TelegramBotToken        string
	TelegramBotUsername     string
	TelegramUpdateMode      string
	TelegramWebhookSecret   string
	MiniAppShortName        string
	PublicBaseURL           string
	DefaultTimeZone         *time.Location
	ImportInterval          time.Duration
	ImportHorizonDays       int
	PinFormat               string
	ExternalDeliveryEnabled bool
	TestAuthEnabled         bool
}

func Load(getenv func(string) string) (Config, error) {
	value := func(name, fallback string) string {
		if s := strings.TrimSpace(getenv(name)); s != "" {
			return s
		}
		return fallback
	}
	cfg := Config{
		Env:                   value("APP_ENV", "local"),
		HTTPAddr:              value("HTTP_ADDR", ":8080"),
		DatabaseURL:           value("DATABASE_URL", ""),
		TelegramBotToken:      value("TELEGRAM_BOT_TOKEN", ""),
		TelegramBotUsername:   value("TELEGRAM_BOT_USERNAME", ""),
		TelegramUpdateMode:    value("TELEGRAM_UPDATE_MODE", "polling"),
		TelegramWebhookSecret: value("TELEGRAM_WEBHOOK_SECRET", ""),
		MiniAppShortName:      value("MINI_APP_SHORT_NAME", "quiz"),
		PublicBaseURL:         value("PUBLIC_BASE_URL", ""),
		PinFormat:             value("PIN_FORMAT", "rich"),
	}
	var err error
	cfg.DefaultTimeZone, err = time.LoadLocation(value("DEFAULT_TIME_ZONE", "Europe/Moscow"))
	if err != nil || cfg.DefaultTimeZone == time.Local {
		return Config{}, errors.New("invalid DEFAULT_TIME_ZONE")
	}
	cfg.ImportInterval, err = time.ParseDuration(value("IMPORT_INTERVAL", "3h"))
	if err != nil || cfg.ImportInterval <= 0 {
		return Config{}, errors.New("IMPORT_INTERVAL must be a positive duration")
	}
	cfg.ImportHorizonDays, err = strconv.Atoi(value("IMPORT_HORIZON_DAYS", "14"))
	if err != nil || cfg.ImportHorizonDays <= 0 {
		return Config{}, errors.New("IMPORT_HORIZON_DAYS must be a positive integer")
	}
	cfg.ExternalDeliveryEnabled, err = strconv.ParseBool(value("EXTERNAL_DELIVERY_ENABLED", "false"))
	if err != nil {
		return Config{}, errors.New("invalid EXTERNAL_DELIVERY_ENABLED")
	}
	cfg.TestAuthEnabled, err = strconv.ParseBool(value("TEST_AUTH_ENABLED", "false"))
	if err != nil {
		return Config{}, errors.New("invalid TEST_AUTH_ENABLED")
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	cfg.TelegramBotUsername = strings.TrimPrefix(cfg.TelegramBotUsername, "@")
	return cfg, nil
}

func (c Config) MiniAppURL() string {
	if c.TelegramBotUsername == "" {
		return ""
	}
	return "https://t.me/" + c.TelegramBotUsername + "/" + c.MiniAppShortName
}

func (c Config) validate() error {
	switch c.Env {
	case "local", "test", "production":
	default:
		return errors.New("invalid APP_ENV")
	}
	if c.TestAuthEnabled && c.Env != "test" {
		return errors.New("TEST_AUTH_ENABLED requires APP_ENV=test")
	}
	db, err := url.Parse(c.DatabaseURL)
	if err != nil || (db.Scheme != "postgres" && db.Scheme != "postgresql") || db.Hostname() == "" {
		return errors.New("invalid DATABASE_URL")
	}
	if c.Env == "production" {
		query := db.Query()
		password, _ := db.User.Password()
		if strings.TrimSpace(password) == "" || password == "CHANGE_ME" || query.Has("password") {
			return errors.New("set the production database password in DATABASE_URL userinfo only")
		}
		if query.Get("sslmode") == "disable" {
			return errors.New("DATABASE_URL cannot disable TLS in production")
		}
	}
	if c.TelegramUpdateMode != "polling" && c.TelegramUpdateMode != "webhook" {
		return errors.New("invalid TELEGRAM_UPDATE_MODE")
	}
	if c.PinFormat != "rich" && c.PinFormat != "text" {
		return errors.New("invalid PIN_FORMAT")
	}
	if c.TelegramBotUsername != "" && !botUsername.MatchString(c.TelegramBotUsername) {
		return errors.New("invalid TELEGRAM_BOT_USERNAME")
	}
	if !appShortName.MatchString(c.MiniAppShortName) {
		return errors.New("invalid MINI_APP_SHORT_NAME")
	}
	if c.Env == "production" || c.ExternalDeliveryEnabled {
		if c.TelegramBotToken == "" || c.TelegramBotUsername == "" {
			return errors.New("TELEGRAM_BOT_TOKEN and TELEGRAM_BOT_USERNAME required")
		}
		if c.TelegramUpdateMode == "webhook" && c.TelegramWebhookSecret == "" {
			return errors.New("TELEGRAM_WEBHOOK_SECRET required for webhook")
		}
		base, err := url.Parse(c.PublicBaseURL)
		if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil {
			return errors.New("PUBLIC_BASE_URL must be an HTTPS URL")
		}
	}
	return nil
}
