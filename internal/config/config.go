// Package config builds runtime settings from values saved in the web UI (stored in SQLite)
// over built-in defaults. The only environment variables are infrastructure: COMMUTE_DB
// and COMMUTE_LISTEN. Nothing private (addresses, API keys) is ever baked into the image.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the image has no system zoneinfo

	"github.com/samumatic/commute-start-optimizer/internal/slots"
)

type Config struct {
	Home, Work           string // "lat,lon" or a free-text address
	HomeLabel, WorkLabel string // human-readable address picked in the UI; may be empty
	Location             *time.Location

	Morning, Evening slots.Window
	Step             time.Duration
	Weekdays         []time.Weekday
	TargetArrival    slots.Clock // latest acceptable arrival for the morning trip; zero = none
	HasTarget        bool

	GoogleKey, TomTomKey string
	GoogleDailyCap       int
	TomTomDailyCap       int

	PredictAt   slots.Clock // daily time to fetch predicted curves for the same day
	RoadworksAt slots.Clock

	AutobahnRoads   []string
	RoadworksRadius float64 // metres

	// Optional single sign-on next to the local account.
	OIDCIssuer, OIDCClientID, OIDCClientSecret string
	OIDCAllowed                                string // comma-separated emails, user names or groups
	OIDCName                                   string // sign-in button label

	PublicReport bool // report and CSV readable without signing in

	// Infrastructure, from env: needed before the database is open.
	DBPath string
	Listen string
}

// Editable lists the keys the settings page may save, with their built-in defaults.
var Editable = []struct{ Key, Default string }{
	{"COMMUTE_HOME", ""},
	{"COMMUTE_HOME_LABEL", ""},
	{"COMMUTE_WORK", ""},
	{"COMMUTE_WORK_LABEL", ""},
	{"COMMUTE_TZ", "Europe/Berlin"},
	{"COMMUTE_WEEKDAYS", "Mon,Tue,Wed,Thu,Fri"},
	{"COMMUTE_MORNING", "05:00-09:00"},
	{"COMMUTE_EVENING", "15:30-19:30"},
	{"COMMUTE_STEP", "10m"},
	{"COMMUTE_TARGET_ARRIVAL", "08:30"},
	{"COMMUTE_PREDICT_AT", "03:00"},
	{"COMMUTE_ROADWORKS_AT", "04:00"},
	{"GOOGLE_MAPS_API_KEY", ""},
	{"TOMTOM_API_KEY", ""},
	{"GOOGLE_DAILY_CAP", "150"},
	{"TOMTOM_DAILY_CAP", "600"},
	{"ROADWORKS_RADIUS_M", "500"},
	// Autobahns plausibly on the route corridor; override as needed.
	{"AUTOBAHN_ROADS", "A1,A2,A3,A4,A31,A40,A42,A43,A44,A45,A46,A52,A57,A59,A535,A559"},
	{"OIDC_ISSUER", ""},
	{"OIDC_CLIENT_ID", ""},
	{"OIDC_CLIENT_SECRET", ""},
	{"OIDC_ALLOWED", ""},
	{"OIDC_NAME", "single sign-on"},
	{"PUBLIC_REPORT", "off"},
}

// IsEditable reports whether key may be saved from the web UI.
func IsEditable(key string) bool {
	for _, f := range Editable {
		if f.Key == key {
			return true
		}
	}
	return false
}

// Fallback is the built-in default of key, used while nothing is saved.
func Fallback(key string) string {
	for _, f := range Editable {
		if f.Key == key {
			return f.Default
		}
	}
	return ""
}

// Source says where the effective value of key comes from: "saved" or "default".
func Source(key string, saved map[string]string) string {
	if strings.TrimSpace(saved[key]) != "" {
		return "saved"
	}
	return "default"
}

// Value is the effective raw value of key.
func Value(key string, saved map[string]string) string {
	if v := strings.TrimSpace(saved[key]); v != "" && IsEditable(key) {
		return v
	}
	return Fallback(key)
}

// Load returns the defaults (no addresses, no keys).
func Load() (*Config, error) { return LoadWith(nil) }

// LoadWith layers saved settings over the defaults. Errors name the offending key.
func LoadWith(saved map[string]string) (*Config, error) {
	get := func(k string) string { return Value(k, saved) }
	c := &Config{
		Home:      get("COMMUTE_HOME"),
		HomeLabel: get("COMMUTE_HOME_LABEL"),
		Work:      get("COMMUTE_WORK"),
		WorkLabel: get("COMMUTE_WORK_LABEL"),
		GoogleKey: get("GOOGLE_MAPS_API_KEY"),
		TomTomKey: get("TOMTOM_API_KEY"),

		OIDCIssuer:       get("OIDC_ISSUER"),
		OIDCClientID:     get("OIDC_CLIENT_ID"),
		OIDCClientSecret: get("OIDC_CLIENT_SECRET"),
		OIDCAllowed:      get("OIDC_ALLOWED"),
		OIDCName:         get("OIDC_NAME"),
		PublicReport:     get("PUBLIC_REPORT") == "on",
		DBPath:           envOr("COMMUTE_DB", "/data/commute.db"),
		Listen:           envOr("COMMUTE_LISTEN", ":8080"),
	}
	var err error
	if c.Location, err = time.LoadLocation(get("COMMUTE_TZ")); err != nil {
		return nil, &KeyError{"COMMUTE_TZ", err}
	}
	if c.Morning, err = slots.ParseWindow(get("COMMUTE_MORNING")); err != nil {
		return nil, &KeyError{"COMMUTE_MORNING", err}
	}
	if c.Evening, err = slots.ParseWindow(get("COMMUTE_EVENING")); err != nil {
		return nil, &KeyError{"COMMUTE_EVENING", err}
	}
	if c.Step, err = time.ParseDuration(get("COMMUTE_STEP")); err != nil || c.Step < time.Minute || c.Step%time.Minute != 0 {
		return nil, &KeyError{"COMMUTE_STEP", fmt.Errorf("must be whole minutes, at least 1m")}
	}
	if c.Weekdays, err = slots.ParseWeekdays(get("COMMUTE_WEEKDAYS")); err != nil {
		return nil, &KeyError{"COMMUTE_WEEKDAYS", err}
	}
	if v := get("COMMUTE_TARGET_ARRIVAL"); v != "off" {
		if c.TargetArrival, err = slots.ParseClock(v); err != nil {
			return nil, &KeyError{"COMMUTE_TARGET_ARRIVAL", err}
		}
		c.HasTarget = true
	}
	if c.PredictAt, err = slots.ParseClock(get("COMMUTE_PREDICT_AT")); err != nil {
		return nil, &KeyError{"COMMUTE_PREDICT_AT", err}
	}
	if c.RoadworksAt, err = slots.ParseClock(get("COMMUTE_ROADWORKS_AT")); err != nil {
		return nil, &KeyError{"COMMUTE_ROADWORKS_AT", err}
	}
	for _, n := range []struct {
		key string
		dst *int
	}{{"GOOGLE_DAILY_CAP", &c.GoogleDailyCap}, {"TOMTOM_DAILY_CAP", &c.TomTomDailyCap}} {
		if *n.dst, err = strconv.Atoi(get(n.key)); err != nil || *n.dst < 0 {
			return nil, &KeyError{n.key, fmt.Errorf("must be a whole number >= 0")}
		}
	}
	if c.RoadworksRadius, err = strconv.ParseFloat(get("ROADWORKS_RADIUS_M"), 64); err != nil || c.RoadworksRadius <= 0 {
		return nil, &KeyError{"ROADWORKS_RADIUS_M", fmt.Errorf("must be a positive number")}
	}
	for _, r := range strings.Split(get("AUTOBAHN_ROADS"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			c.AutobahnRoads = append(c.AutobahnRoads, r)
		}
	}
	return c, nil
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// KeyError is a bad value for one setting.
type KeyError struct {
	Key string
	Err error
}

func (e *KeyError) Error() string { return e.Key + ": " + e.Err.Error() }
func (e *KeyError) Unwrap() error { return e.Err }

// Validate checks what the collector needs; the report server alone does not need it.
func (c *Config) Validate() error {
	if c.Home == "" || c.Work == "" {
		return fmt.Errorf("home and work address must be set")
	}
	if c.GoogleKey == "" && c.TomTomKey == "" {
		return fmt.Errorf("set a Google and/or TomTom API key")
	}
	return nil
}

// OIDCEnabled reports whether single sign-on is configured.
func (c *Config) OIDCEnabled() bool { return c.OIDCIssuer != "" && c.OIDCClientID != "" }

// Live holds the current config; the settings page swaps it, the scheduler and report read it.
type Live struct {
	mu  sync.RWMutex
	cur *Config
}

func NewLive(c *Config) *Live { return &Live{cur: c} }

func (l *Live) Get() *Config {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.cur
}

func (l *Live) Set(c *Config) {
	l.mu.Lock()
	l.cur = c
	l.mu.Unlock()
}
