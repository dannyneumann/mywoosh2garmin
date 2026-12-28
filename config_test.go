package main

import (
	"strings"
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	for _, k := range []string{"DATA_DIR", "LISTEN_ADDR", "SYNC_INTERVAL", "SYNC_DAYS", "WEB_TOKEN", "WEB_TOKEN_FILE",
		"MYWHOOSH_EMAIL", "MYWHOOSH_PASSWORD", "MYWHOOSH_PASSWORD_FILE", "GARMIN_EMAIL", "GARMIN_PASSWORD", "GARMIN_PASSWORD_FILE"} {
		t.Setenv(k, "")
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	clearEnv(t)
	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != "/data" || c.ListenAddr != ":8080" || c.Interval != 30*time.Minute || c.Days != 10 || c.WebToken != "" {
		t.Fatalf("defaults: %+v", c)
	}
	if c.healthURL() != "http://127.0.0.1:8080/healthz" {
		t.Fatalf("healthURL %s", c.healthURL())
	}
}

func TestLoadConfigInvalid(t *testing.T) {
	for _, tc := range []struct{ key, val, want string }{
		{"SYNC_INTERVAL", "soon", "keine gültige Dauer"},
		{"SYNC_INTERVAL", "1m", "kürzer als das Minimum"},
		{"SYNC_DAYS", "0", "SYNC_DAYS"},
		{"SYNC_DAYS", "ten", "SYNC_DAYS"},
		{"LISTEN_ADDR", "8080", "LISTEN_ADDR"},
		{"WEB_TOKEN_FILE", "/nope/missing", "WEB_TOKEN_FILE"},
		{"MYWHOOSH_PASSWORD_FILE", "/nope/missing", "MYWHOOSH_PASSWORD_FILE"},
		{"GARMIN_PASSWORD_FILE", "/nope/missing", "GARMIN_PASSWORD_FILE"},
	} {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			clearEnv(t)
			t.Setenv(tc.key, tc.val)
			_, err := LoadConfig()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestLoadConfigValues(t *testing.T) {
	clearEnv(t)
	t.Setenv("SYNC_INTERVAL", "1h")
	t.Setenv("SYNC_DAYS", "3")
	t.Setenv("GARMIN_EMAIL", "g@x.y")
	t.Setenv("GARMIN_PASSWORD", "pw")
	c, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.Interval != time.Hour || c.Days != 3 || !c.Garmin.Set() || c.MyWhoosh.Set() {
		t.Fatalf("%+v", c)
	}
}
