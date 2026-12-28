package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"mywhoosh2garmin/internal/syncer"
)

// MinInterval is the shortest allowed SYNC_INTERVAL.
const MinInterval = 5 * time.Minute

// Config is the server configuration, read from the environment.
type Config struct {
	DataDir    string
	ListenAddr string
	Interval   time.Duration
	Days       int
	WebToken   string
	MyWhoosh   syncer.Credentials
	Garmin     syncer.Credentials
}

func envDefault(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// LoadConfig reads and validates the configuration.
func LoadConfig() (Config, error) {
	c := Config{
		DataDir:    envDefault("DATA_DIR", "/data"),
		ListenAddr: envDefault("LISTEN_ADDR", ":8080"),
	}

	iv := envDefault("SYNC_INTERVAL", "30m")
	d, err := time.ParseDuration(iv)
	if err != nil {
		return c, fmt.Errorf("SYNC_INTERVAL %q ist keine gültige Dauer (z. B. 30m, 1h): %w", iv, err)
	}
	if d < MinInterval {
		return c, fmt.Errorf("SYNC_INTERVAL %s ist kürzer als das Minimum von %s", d, MinInterval)
	}
	c.Interval = d

	days := envDefault("SYNC_DAYS", "10")
	n, err := strconv.Atoi(days)
	if err != nil || n < 1 {
		return c, fmt.Errorf("SYNC_DAYS %q muss eine ganze Zahl ≥ 1 sein", days)
	}
	c.Days = n

	if _, _, err := net.SplitHostPort(c.ListenAddr); err != nil {
		return c, fmt.Errorf("LISTEN_ADDR %q: %w", c.ListenAddr, err)
	}

	if c.WebToken, err = syncer.EnvOrFile("WEB_TOKEN"); err != nil {
		return c, err
	}
	if c.MyWhoosh, err = syncer.CredentialsFromEnv("MYWHOOSH"); err != nil {
		return c, err
	}
	if c.Garmin, err = syncer.CredentialsFromEnv("GARMIN"); err != nil {
		return c, err
	}
	return c, nil
}

// healthURL is the local URL of /healthz for the healthcheck subcommand.
func (c Config) healthURL() string {
	_, port, _ := net.SplitHostPort(c.ListenAddr)
	return "http://127.0.0.1:" + port + "/healthz"
}
