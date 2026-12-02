// Package config builds runtime settings from three layers, highest first:
// values saved in the web UI (stored in SQLite), environment variables, built-in defaults.
// Nothing private (addresses, API keys) is ever baked into the image.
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

	// Env-only: needed before the database is open, or guarding the settings page.
	DBPath        string
	Listen        string
	AdminPassword string
}

// Editable lists the keys the settings page may save, with their built-in defaults.
// Anything not listed here is env-only.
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

// Fallback is the value key has without a saved setting: env, else built-in default.
func Fallback(key string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	for _, f := range Editable {
		if f.Key == key {
			return f.Default
		}
	}
	return ""
}

// Source says where the effective value of key comes from: "saved", "env" or "default".
func Source(key string, saved map[string]string) string {
	if strings.TrimSpace(saved[key]) != "" {
		return "saved"
	}
	if strings.TrimSpace(os.Getenv(key)) != "" {
		return "env"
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

// Load reads env and defaults only.
func Load() (*Config, error) { return LoadWith(nil) }

// LoadWith layers saved settings over env and defaults. Errors name the offending key.
func LoadWith(saved map[string]string) (*Config, error) {
	get := func(k string) string { return Value(k, saved) }
	c := &Config{
		Home:          get("COMMUTE_HOME"),
		HomeLabel:     get("COMMUTE_HOME_LABEL"),
		Work:          get("COMMUTE_WORK"),
		WorkLabel:     get("COMMUTE_WORK_LABEL"),
		GoogleKey:     get("GOOGLE_MAPS_API_KEY"),
		TomTomKey:     get("TOMTOM_API_KEY"),
		DBPath:        envOr("COMMUTE_DB", "/data/commute.db"),
		Listen:        envOr("COMMUTE_LISTEN", ":8080"),
		AdminPassword: CleanSecret(os.Getenv("COMMUTE_ADMIN_PASSWORD")),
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

// CleanSecret drops whitespace and one pair of surrounding quotes that env injection
// (compose files, secret stores) tends to leave around a value.
func CleanSecret(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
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
