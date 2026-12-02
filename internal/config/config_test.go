package config

import (
	"errors"
	"testing"
	"time"
)

func TestLayers(t *testing.T) {
	t.Setenv("COMMUTE_MORNING", "06:00-08:00") // env is not a settings source
	c, err := LoadWith(map[string]string{"COMMUTE_STEP": "15m", "COMMUTE_DB": "/evil.db"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Morning.From.String() != "05:00" {
		t.Fatalf("env leaked into settings: %v", c.Morning)
	}
	if c.Step != 15*time.Minute {
		t.Fatalf("saved not applied: %v", c.Step)
	}
	if c.DBPath == "/evil.db" {
		t.Fatal("infrastructure key taken from saved settings")
	}
	if got := Source("COMMUTE_STEP", map[string]string{"COMMUTE_STEP": "15m"}); got != "saved" {
		t.Fatal(got)
	}
	if got := Source("COMMUTE_EVENING", nil); got != "default" {
		t.Fatal(got)
	}
	if c.OIDCEnabled() {
		t.Fatal("oidc on by default")
	}
}

func TestKeyError(t *testing.T) {
	_, err := LoadWith(map[string]string{"COMMUTE_EVENING": "19:00-18:00"})
	var ke *KeyError
	if !errors.As(err, &ke) || ke.Key != "COMMUTE_EVENING" {
		t.Fatalf("got %v", err)
	}
	if _, err := LoadWith(map[string]string{"COMMUTE_STEP": "90s"}); err == nil {
		t.Fatal("90s step accepted")
	}
}
