package config

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	botUsername   = regexp.MustCompile(`^@?\w{1,32}$`)
	appShortName  = regexp.MustCompile(`^\w{3,30}$`)
	webhookSecret = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,256}$`)
	botToken      = regexp.MustCompile(`^[a-zA-Z0-9:_-]+$`)
)

type Config struct {
	Env                     string
	HTTPAddr                string
	DatabaseURL             string
	TelegramBotToken        string
	TelegramAPIID           int
	TelegramAPIHash         string
	TelegramBotUsername     string
	TelegramUpdateMode      string
	TelegramWebhookSecret   string
	MiniAppShortName        string
	PublicBaseURL           string
	DefaultTimeZone         *time.Location
	ImportSPBEnabled        bool
	ImportInterval          time.Duration
	ImportHorizonDays       int
	PinFormat               string
	ExternalDeliveryEnabled bool
	TestAuthEnabled         bool
	TestChatIDs             map[int64]bool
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
	cfg.TelegramAPIHash = value("TELEGRAM_API_HASH", "")
	if raw := value("TELEGRAM_API_ID", ""); raw != "" || cfg.TelegramAPIHash != "" {
		id, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || id <= 0 || !regexp.MustCompile(`^[a-fA-F0-9]{32}$`).MatchString(cfg.TelegramAPIHash) {
			return Config{}, errors.New("invalid TELEGRAM_API_ID or TELEGRAM_API_HASH")
		}
		cfg.TelegramAPIID = int(id)
	}
	cfg.DefaultTimeZone, err = time.LoadLocation(value("DEFAULT_TIME_ZONE", "Europe/Moscow"))
	if err != nil || cfg.DefaultTimeZone == time.Local {
		return Config{}, errors.New("invalid DEFAULT_TIME_ZONE")
	}
	cfg.ImportSPBEnabled, err = strconv.ParseBool(value("IMPORT_SPB_ENABLED", strconv.FormatBool(cfg.Env == "production")))
	if err != nil {
		return Config{}, errors.New("IMPORT_SPB_ENABLED must be a boolean")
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
	if raw := value("TEST_CHAT_IDS", ""); raw != "" {
		cfg.TestChatIDs = make(map[int64]bool)
		for _, part := range strings.Split(raw, ",") {
			id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err != nil || id >= 0 || cfg.TestChatIDs[id] {
				return Config{}, errors.New("TEST_CHAT_IDS must contain distinct negative group IDs")
			}
			cfg.TestChatIDs[id] = true
		}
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

func validPort(port string) bool {
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n > 0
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
	host, port, err := net.SplitHostPort(c.HTTPAddr)
	ephemeral := c.Env == "test" && port == "0"
	if err != nil || (!ephemeral && !validPort(port)) || strings.ContainsAny(host, "/?#@ \t\r\n") {
		return errors.New("invalid HTTP_ADDR")
	}
	if c.Env == "production" && len(c.TestChatIDs) != 0 {
		return errors.New("TEST_CHAT_IDS forbidden in production")
	}
	if c.Env != "production" && c.ExternalDeliveryEnabled && len(c.TestChatIDs) == 0 {
		return errors.New("TEST_CHAT_IDS required for test delivery")
	}
	db, err := url.Parse(c.DatabaseURL)
	if err != nil || (db.Scheme != "postgres" && db.Scheme != "postgresql") || db.Hostname() == "" ||
		db.Port() != "" && !validPort(db.Port()) || db.Fragment != "" {
		return errors.New("invalid DATABASE_URL")
	}
	if c.Env == "production" {
		query := db.Query()
		password, _ := db.User.Password()
		if strings.TrimSpace(password) == "" || password == "CHANGE_ME" || query.Has("password") {
			return errors.New("set the production database password in DATABASE_URL userinfo only")
		}
		if len(query["sslmode"]) != 1 || query.Get("sslmode") != "verify-full" {
			return errors.New("production DATABASE_URL requires sslmode=verify-full")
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
	if c.TelegramUpdateMode == "polling" && c.TelegramWebhookSecret != "" {
		return errors.New("polling cannot use TELEGRAM_WEBHOOK_SECRET")
	}
	webhook := c.TelegramUpdateMode == "webhook"
	if webhook && !webhookSecret.MatchString(c.TelegramWebhookSecret) {
		return errors.New("invalid TELEGRAM_WEBHOOK_SECRET")
	}
	required := c.Env == "production" || c.ExternalDeliveryEnabled || webhook
	if required && (!botToken.MatchString(c.TelegramBotToken) || c.TelegramBotUsername == "") {
		return errors.New("TELEGRAM_BOT_TOKEN and TELEGRAM_BOT_USERNAME required")
	}
	if required || c.PublicBaseURL != "" {
		base, err := url.Parse(c.PublicBaseURL)
		if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil ||
			strings.HasSuffix(base.Host, ":") || base.Port() != "" && !validPort(base.Port()) ||
			strings.ContainsAny(c.PublicBaseURL, "?#") || base.Path != "" && base.EscapedPath() != "/" {
			return errors.New("PUBLIC_BASE_URL must be an HTTPS origin")
		}
	}
	return nil
}
