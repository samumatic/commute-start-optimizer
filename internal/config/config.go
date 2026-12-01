// Package config loads runtime settings from environment variables.
// Nothing private (addresses, API keys) is ever baked into the image.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the image has no system zoneinfo

	"github.com/samumatic/commute-start-optimizer/internal/slots"
)

type Config struct {
	Home, Work string // addresses or "lat,lon"
	Location   *time.Location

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

	DBPath string
	Listen string
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func Load() (*Config, error) {
	c := &Config{
		Home:      env("COMMUTE_HOME", ""),
		Work:      env("COMMUTE_WORK", ""),
		GoogleKey: env("GOOGLE_MAPS_API_KEY", ""),
		TomTomKey: env("TOMTOM_API_KEY", ""),
		DBPath:    env("COMMUTE_DB", "/data/commute.db"),
		Listen:    env("COMMUTE_LISTEN", ":8080"),
	}
	var err error
	if c.Location, err = time.LoadLocation(env("COMMUTE_TZ", "Europe/Berlin")); err != nil {
		return nil, fmt.Errorf("COMMUTE_TZ: %w", err)
	}
	if c.Morning, err = slots.ParseWindow(env("COMMUTE_MORNING", "05:00-09:00")); err != nil {
		return nil, fmt.Errorf("COMMUTE_MORNING: %w", err)
	}
	if c.Evening, err = slots.ParseWindow(env("COMMUTE_EVENING", "15:30-19:30")); err != nil {
		return nil, fmt.Errorf("COMMUTE_EVENING: %w", err)
	}
	if c.Step, err = time.ParseDuration(env("COMMUTE_STEP", "10m")); err != nil || c.Step < time.Minute {
		return nil, fmt.Errorf("COMMUTE_STEP must be a duration >= 1m")
	}
	if c.Weekdays, err = slots.ParseWeekdays(env("COMMUTE_WEEKDAYS", "Mon,Tue,Wed,Thu,Fri")); err != nil {
		return nil, fmt.Errorf("COMMUTE_WEEKDAYS: %w", err)
	}
	if v := env("COMMUTE_TARGET_ARRIVAL", "08:30"); v != "off" {
		if c.TargetArrival, err = slots.ParseClock(v); err != nil {
			return nil, fmt.Errorf("COMMUTE_TARGET_ARRIVAL: %w", err)
		}
		c.HasTarget = true
	}
	if c.PredictAt, err = slots.ParseClock(env("COMMUTE_PREDICT_AT", "03:00")); err != nil {
		return nil, fmt.Errorf("COMMUTE_PREDICT_AT: %w", err)
	}
	if c.RoadworksAt, err = slots.ParseClock(env("COMMUTE_ROADWORKS_AT", "04:00")); err != nil {
		return nil, fmt.Errorf("COMMUTE_ROADWORKS_AT: %w", err)
	}
	if c.GoogleDailyCap, err = strconv.Atoi(env("GOOGLE_DAILY_CAP", "150")); err != nil {
		return nil, fmt.Errorf("GOOGLE_DAILY_CAP: %w", err)
	}
	if c.TomTomDailyCap, err = strconv.Atoi(env("TOMTOM_DAILY_CAP", "600")); err != nil {
		return nil, fmt.Errorf("TOMTOM_DAILY_CAP: %w", err)
	}
	if c.RoadworksRadius, err = strconv.ParseFloat(env("ROADWORKS_RADIUS_M", "500"), 64); err != nil {
		return nil, fmt.Errorf("ROADWORKS_RADIUS_M: %w", err)
	}
	// Autobahns plausibly on the route corridor; override as needed.
	for _, r := range strings.Split(env("AUTOBAHN_ROADS", "A1,A2,A3,A4,A31,A40,A42,A43,A44,A45,A46,A52,A57,A59,A535,A559"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			c.AutobahnRoads = append(c.AutobahnRoads, r)
		}
	}
	return c, nil
}

// Validate checks what the collector needs; the report server alone does not need it.
func (c *Config) Validate() error {
	if c.Home == "" || c.Work == "" {
		return fmt.Errorf("COMMUTE_HOME and COMMUTE_WORK must be set")
	}
	if c.GoogleKey == "" && c.TomTomKey == "" {
		return fmt.Errorf("set GOOGLE_MAPS_API_KEY and/or TOMTOM_API_KEY")
	}
	return nil
}
