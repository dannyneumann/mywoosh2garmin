package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mywhoosh2garmin/internal/fakeapi"
	"mywhoosh2garmin/internal/syncer"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf safeBuffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf.Buffer
}

// safeBuffer serializes writes from the server goroutines.
type safeBuffer struct {
	bytes.Buffer
	mu chanMutex
}

type chanMutex chan struct{}

func (b *safeBuffer) Write(p []byte) (int, error) {
	if b.mu == nil {
		b.mu = make(chanMutex, 1)
	}
	b.mu <- struct{}{}
	defer func() { <-b.mu }()
	return b.Buffer.Write(p)
}

type client struct {
	t     *testing.T
	base  string
	token string
}

func (c client) do(method, path string, body any) (int, string) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (c client) status() statusResponse {
	c.t.Helper()
	code, body := c.do("GET", "/api/status", nil)
	if code != 200 {
		c.t.Fatalf("status %d %s", code, body)
	}
	var s statusResponse
	json.Unmarshal([]byte(body), &s)
	return s
}

func startRun(t *testing.T, cfg Config) (client, func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	addrCh := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, func(a string) { addrCh <- a }) }()
	var addr string
	select {
	case addr = <-addrCh:
	case err := <-done:
		cancel()
		t.Fatalf("run ended early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start")
	}
	stop := func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("run did not stop")
			return nil
		}
	}
	t.Cleanup(func() { cancel() })
	return client{t: t, base: "http://" + addr, token: cfg.WebToken}, stop
}

func TestRunEndToEnd(t *testing.T) {
	logs := captureLog(t)
	api := fakeapi.Start()
	defer api.Close()
	api.AddActivity("r1", "Tempo Ride", time.Now().Add(-3*time.Hour))

	cfg := Config{
		DataDir: filepath.Join(t.TempDir(), "data"), ListenAddr: "127.0.0.1:0",
		Interval: time.Hour, Days: 10, WebToken: "web-secret",
		MyWhoosh: syncer.Credentials{Email: fakeapi.Email, Password: fakeapi.Password},
	}
	c, stop := startRun(t, cfg)

	if code, _ := (client{t: t, base: c.base}).do("GET", "/healthz", nil); code != 200 {
		t.Fatalf("healthz %d", code)
	}
	if code, _ := (client{t: t, base: c.base}).do("GET", "/api/status", nil); code != 401 {
		t.Fatalf("status without token %d", code)
	}

	waitFor(t, func() bool { return !c.status().Running && c.status().LastRun != nil })
	s := c.status()
	if !s.MyWhoosh.Connected || s.Garmin.Connected || s.LastRun.Error != "Garmin: Login erforderlich" {
		t.Fatalf("after first run: %+v", s)
	}

	if code, body := c.do("POST", "/api/login/garmin", map[string]string{"email": fakeapi.Email, "password": "wrong"}); code != 400 {
		t.Fatalf("wrong garmin login %d %s", code, body)
	}
	if code, body := c.do("POST", "/api/login/garmin", map[string]string{"email": fakeapi.Email, "password": fakeapi.Password}); code != 200 {
		t.Fatalf("garmin login %d %s", code, body)
	}
	if code, body := c.do("POST", "/api/sync", map[string]any{}); code != 202 {
		t.Fatalf("sync %d %s", code, body)
	}
	waitFor(t, func() bool {
		_, body := c.do("GET", "/api/history", nil)
		return strings.Contains(body, `"result":"hochgeladen"`)
	})
	if ups := api.Uploads(); len(ups) != 1 || ups[0].Name != "mywhoosh_r1.fit" {
		t.Fatalf("uploads %+v", ups)
	}

	hc := cfg
	hc.ListenAddr = strings.TrimPrefix(c.base, "http://")
	if code := healthcheck(hc); code != 0 {
		t.Fatalf("healthcheck = %d", code)
	}

	if err := stop(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if code := healthcheck(hc); code != 1 {
		t.Fatalf("healthcheck after stop = %d", code)
	}

	out := logs.String()
	for _, want := range []string{"WARNUNG", "Beende", "Beendet", "hochgeladen=1"} {
		if want == "WARNUNG" {
			if strings.Contains(out, want) {
				t.Error("no warning expected when WEB_TOKEN is set")
			}
			continue
		}
		if !strings.Contains(out, want) {
			t.Errorf("log misses %q", want)
		}
	}
	for _, secret := range []string{fakeapi.Password, "web-secret"} {
		if strings.Contains(out, secret) {
			t.Errorf("secret %q leaked into the log", secret)
		}
	}

	// Restart on the same data dir: sessions and history survive.
	c2, stop2 := startRun(t, cfg)
	s2 := c2.status()
	if !s2.MyWhoosh.Connected || !s2.Garmin.Connected {
		t.Fatalf("after restart: %+v", s2)
	}
	waitFor(t, func() bool { return !c2.status().Running && c2.status().LastRun != nil })
	if lr := c2.status().LastRun; lr.Skipped != 1 || lr.Uploaded != 0 {
		t.Fatalf("restart run: %+v", lr)
	}
	stop2()
}

func TestRunWarnsWithoutToken(t *testing.T) {
	logs := captureLog(t)
	cfg := Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Interval: time.Hour, Days: 1}
	_, stop := startRun(t, cfg)
	stop()
	if !strings.Contains(logs.String(), "WARNUNG: WEB_TOKEN ist nicht gesetzt") {
		t.Fatal("missing warning")
	}
}

func TestRunErrors(t *testing.T) {
	captureLog(t)
	ctx := context.Background()
	base := Config{ListenAddr: "127.0.0.1:0", Interval: time.Hour, Days: 1}

	cfg := base
	cfg.DataDir = "/dev/null/data"
	if err := run(ctx, cfg, nil); err == nil || !strings.Contains(err.Error(), "Datenverzeichnis") {
		t.Fatalf("bad data dir: %v", err)
	}

	cfg.DataDir = t.TempDir()
	os.WriteFile(filepath.Join(cfg.DataDir, "history.json"), []byte("{"), 0o600)
	if err := run(ctx, cfg, nil); err == nil || !strings.Contains(err.Error(), "beschädigt") {
		t.Fatalf("corrupt history: %v", err)
	}
	os.Remove(filepath.Join(cfg.DataDir, "history.json"))
	os.WriteFile(filepath.Join(cfg.DataDir, "synced.json"), []byte("{"), 0o600)
	if err := run(ctx, cfg, nil); err == nil || !strings.Contains(err.Error(), "beschädigt") {
		t.Fatalf("corrupt store: %v", err)
	}
	os.Remove(filepath.Join(cfg.DataDir, "synced.json"))

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	cfg.ListenAddr = ln.Addr().String()
	if err := run(ctx, cfg, nil); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("port in use: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "history.json")); !os.IsNotExist(err) {
		t.Fatal("no sync run may start when the port is taken")
	}
}

func TestRealMain(t *testing.T) {
	logs := captureLog(t)
	clearEnv(t)
	noSignals := func(ctx context.Context) (context.Context, context.CancelFunc) { return context.WithCancel(ctx) }
	cancelled := func(ctx context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return ctx, cancel
	}

	if code := realMain([]string{"version"}, noSignals); code != 0 {
		t.Fatalf("version = %d", code)
	}
	if code := realMain([]string{"bogus"}, noSignals); code != 2 {
		t.Fatalf("unknown command = %d", code)
	}

	t.Setenv("SYNC_INTERVAL", "1s")
	if code := realMain(nil, noSignals); code != 2 {
		t.Fatalf("bad config = %d", code)
	}
	t.Setenv("SYNC_INTERVAL", "")

	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(404)
		}
	}))
	defer healthy.Close()
	sick := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer sick.Close()
	t.Setenv("LISTEN_ADDR", strings.TrimPrefix(healthy.URL, "http://"))
	if code := realMain([]string{"healthcheck"}, noSignals); code != 0 {
		t.Fatalf("healthcheck healthy = %d", code)
	}
	t.Setenv("LISTEN_ADDR", strings.TrimPrefix(sick.URL, "http://"))
	if code := realMain([]string{"healthcheck"}, noSignals); code != 1 {
		t.Fatalf("healthcheck sick = %d", code)
	}

	t.Setenv("LISTEN_ADDR", "127.0.0.1:0")
	t.Setenv("DATA_DIR", t.TempDir())
	if code := realMain(nil, cancelled); code != 0 {
		t.Fatalf("serve + immediate shutdown = %d (%s)", code, logs.String())
	}
	t.Setenv("DATA_DIR", "/dev/null/x")
	if code := realMain(nil, cancelled); code != 1 {
		t.Fatalf("run error = %d", code)
	}
	if !strings.Contains(logs.String(), "Fehler: Datenverzeichnis") {
		t.Fatal("run error must be logged")
	}
}
