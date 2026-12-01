// Package config reads GoCasa's env-only configuration (spec §11).
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultAddr is ADDR when unset.
const DefaultAddr = ":8080"

// DefaultMDNSName is MDNS_NAME when unset.
const DefaultMDNSName = "GoCasa"

type Config struct {
	LogLevel      slog.Level
	Addr          string
	BaseURL       *url.URL
	DataDir       string
	Location      *time.Location // from TZ: the Household's default zone
	EncryptionKey []byte         // 32 bytes, AES-256
	SessionSecret []byte
	// The Household's own Google OAuth client; empty ID = Google not set up.
	GoogleClientID, GoogleClientSecret string
	GoogleRedirectURI                  string // default ${BASE_URL}/auth/google/callback
	// MDNS turns on the DNS-SD advert the Display app finds GoCasa by.
	MDNS     bool
	MDNSName string // the advert's instance name, default GoCasa
}

// Load builds a Config from getenv (os.Getenv in main, a map in tests).
func Load(getenv func(string) string) (Config, error) {
	c := Config{
		Addr:    getenv("ADDR"),
		DataDir: getenv("DATA_DIR"),

		GoogleClientID:     getenv("GOOGLE_CLIENT_ID"),
		GoogleClientSecret: getenv("GOOGLE_CLIENT_SECRET"),
		GoogleRedirectURI:  getenv("GOOGLE_REDIRECT_URI"),

		MDNSName: getenv("MDNS_NAME"),
	}
	if c.Addr == "" {
		c.Addr = DefaultAddr
	}
	if c.DataDir == "" {
		c.DataDir = "/data"
	}
	if c.MDNSName == "" {
		c.MDNSName = DefaultMDNSName
	}
	var errs []error
	switch getenv("LOG_LEVEL") {
	case "", "info":
		c.LogLevel = slog.LevelInfo
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "warn":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		errs = append(errs, errors.New("LOG_LEVEL must be debug, info, warn, or error"))
	}

	if raw := getenv("MDNS"); raw != "" {
		if on, err := strconv.ParseBool(raw); err != nil {
			errs = append(errs, fmt.Errorf("MDNS %q must be 1 (advertise on the LAN) or 0", raw))
		} else {
			c.MDNS = on
		}
	}
	// One DNS label is 63 bytes; leave room for the " (99)" a name conflict adds.
	if c.MDNS && len(c.MDNSName) > 58 {
		errs = append(errs, fmt.Errorf("MDNS_NAME must be at most 58 bytes, got %d", len(c.MDNSName)))
	}

	if raw := getenv("BASE_URL"); raw == "" {
		errs = append(errs, errors.New("BASE_URL is required, e.g. https://casa.example.com"))
	} else if u, err := url.Parse(strings.TrimSuffix(raw, "/")); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		errs = append(errs, errors.New("BASE_URL must be an absolute http(s) URL with no query or fragment"))
	} else {
		c.BaseURL = u
		if c.GoogleRedirectURI == "" {
			c.GoogleRedirectURI = u.String() + "/auth/google/callback"
		}
	}
	if (c.GoogleClientID == "") != (c.GoogleClientSecret == "") {
		errs = append(errs, errors.New("set both GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET, or neither"))
	}

	tz := getenv("TZ")
	if tz == "" {
		tz = "UTC"
	}
	if loc, err := time.LoadLocation(tz); err != nil {
		errs = append(errs, fmt.Errorf("TZ %q is not an IANA zone: %w", tz, err))
	} else {
		c.Location = loc
	}

	if key, err := base64.StdEncoding.DecodeString(getenv("APP_ENCRYPTION_KEY")); err != nil || len(key) != 32 {
		errs = append(errs, errors.New("APP_ENCRYPTION_KEY must be 32 random bytes, base64-encoded (openssl rand -base64 32)"))
	} else {
		c.EncryptionKey = key
	}

	if s := getenv("SESSION_SECRET"); len(s) < 32 {
		errs = append(errs, errors.New("SESSION_SECRET must be at least 32 characters (openssl rand -base64 32)"))
	} else {
		c.SessionSecret = []byte(s)
	}

	return c, errors.Join(errs...)
}
