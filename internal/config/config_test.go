package config

import (
	"errors"
	"testing"
	"time"
)

func TestLayers(t *testing.T) {
	t.Setenv("COMMUTE_MORNING", "06:00-08:00")
	t.Setenv("COMMUTE_STEP", "")
	c, err := LoadWith(map[string]string{"COMMUTE_STEP": "15m", "COMMUTE_DB": "/evil.db"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Morning.From.String() != "06:00" {
		t.Fatalf("env not applied: %v", c.Morning)
	}
	if c.Step != 15*time.Minute {
		t.Fatalf("saved not applied: %v", c.Step)
	}
	if c.DBPath == "/evil.db" {
		t.Fatal("env-only key taken from saved settings")
	}
	if c.Evening.From.String() != "15:30" {
		t.Fatalf("default not applied: %v", c.Evening)
	}
	if got := Source("COMMUTE_STEP", map[string]string{"COMMUTE_STEP": "15m"}); got != "saved" {
		t.Fatal(got)
	}
	if got := Source("COMMUTE_MORNING", nil); got != "env" {
		t.Fatal(got)
	}
	if got := Source("COMMUTE_EVENING", nil); got != "default" {
		t.Fatal(got)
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

func TestCleanSecret(t *testing.T) {
	for in, want := range map[string]string{
		"pw": "pw", " pw\n": "pw", `"pw"`: "pw", "'p w'": "p w", `"pw`: `"pw`, `a"b"`: `a"b"`, "": "",
	} {
		if got := CleanSecret(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
