// Command server is the headless MyWhoosh → Garmin sync service with a
// small web dashboard. Configuration comes from environment variables.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"mywhoosh2garmin/garmin"
	"mywhoosh2garmin/internal/syncer"
)

// version is set at build time via -ldflags "-X main.version=…".
var version = "dev"

func main() {
	log.SetOutput(os.Stdout)
	log.SetFlags(log.LstdFlags)
	os.Exit(realMain(os.Args[1:], func(ctx context.Context) (context.Context, context.CancelFunc) {
		return signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	}))
}

// realMain runs the command and returns the exit code. withSignals derives
// the context that ends the server (SIGINT/SIGTERM in production).
func realMain(args []string, withSignals func(context.Context) (context.Context, context.CancelFunc)) int {
	if len(args) > 0 && args[0] == "version" {
		fmt.Println(version)
		return 0
	}
	cfg, err := LoadConfig()
	if err != nil {
		log.Printf("Konfigurationsfehler: %v", err)
		return 2
	}
	if len(args) > 0 {
		switch args[0] {
		case "healthcheck":
			return healthcheck(cfg)
		default:
			log.Printf("unbekannter Befehl %q (erlaubt: healthcheck, version)", args[0])
			return 2
		}
	}

	ctx, stop := withSignals(context.Background())
	defer stop()
	if err := run(ctx, cfg, nil); err != nil {
		log.Printf("Fehler: %v", err)
		return 1
	}
	return 0
}

func healthcheck(cfg Config) int {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(cfg.healthURL())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "status", resp.StatusCode)
		return 1
	}
	return 0
}

// run serves until ctx ends. ready, if set, receives the listen address.
func run(ctx context.Context, cfg Config, ready func(addr string)) error {
	log.Printf("mywhoosh2garmin server %s – Daten: %s, Intervall: %s, Zeitfenster: %d Tage",
		version, cfg.DataDir, cfg.Interval, cfg.Days)
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("Datenverzeichnis: %w", err)
	}
	if cfg.WebToken == "" {
		log.Printf("WARNUNG: WEB_TOKEN ist nicht gesetzt – die Web-UI ist ohne Anmeldung erreichbar")
	}

	garmin.LogFn = log.Printf
	sessions := syncer.NewSessions(cfg.DataDir, cfg.MyWhoosh, cfg.Garmin)
	sessions.Logf = log.Printf
	sessions.Init()

	history, err := syncer.LoadHistory(cfg.DataDir)
	if err != nil {
		return err
	}
	store, err := syncer.LoadStore(cfg.DataDir)
	if err != nil {
		return err
	}
	sy := &syncer.Syncer{
		Source:  sessions.MyWhoosh(),
		Dest:    sessions.Garmin(),
		Store:   store,
		History: history,
		Days:    cfg.Days,
		Logf:    log.Printf,
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()

	sched := NewScheduler(cfg.Interval, sy.RunOnce)
	srv := &Server{
		backend: sessions, sched: sched, history: history,
		token: cfg.WebToken, interval: cfg.Interval, days: cfg.Days, logf: log.Printf,
	}
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("HTTP-Server: %w", err)
	}
	if ready != nil {
		ready(ln.Addr().String())
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("Web-UI auf %s", ln.Addr())
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	sched.Start(ctx)

	select {
	case <-ctx.Done():
		log.Printf("Beende …")
	case err := <-errCh:
		stop()
		sched.Wait()
		return fmt.Errorf("HTTP-Server: %w", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	sched.Wait()
	log.Printf("Beendet")
	return nil
}
