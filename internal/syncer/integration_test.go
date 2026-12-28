package syncer_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/typedef"

	"mywhoosh2garmin/internal/fakeapi"
	"mywhoosh2garmin/internal/syncer"
)

// End to end through the real MyWhoosh and Garmin clients against fakes.
func TestSyncEndToEnd(t *testing.T) {
	api := fakeapi.Start()
	defer api.Close()
	now := time.Now()
	api.AddActivity("a1", "Alpe du Zwift", now.Add(-2*time.Hour))
	api.AddActivity("a2", "Recovery", now.Add(-time.Hour))
	api.AddActivity("old", "Ancient", now.AddDate(0, 0, -30))
	api.SetDuplicate("a2")

	dir := t.TempDir()
	t.Setenv("MYWHOOSH_EMAIL", fakeapi.Email)
	t.Setenv("MYWHOOSH_PASSWORD", fakeapi.Password)
	t.Setenv("GARMIN_EMAIL", "")
	t.Setenv("GARMIN_PASSWORD", "")
	mwEnv, err := syncer.CredentialsFromEnv("MYWHOOSH")
	if err != nil || !mwEnv.Set() {
		t.Fatalf("env: %+v %v", mwEnv, err)
	}
	gEnv, _ := syncer.CredentialsFromEnv("GARMIN")

	var logs []string
	sessions := syncer.NewSessions(dir, mwEnv, gEnv)
	sessions.Logf = func(f string, a ...any) { logs = append(logs, f) }
	sessions.Init()

	mw, gc := sessions.Status()
	if !mw.Connected || mw.Account != fakeapi.Email || gc.Connected {
		t.Fatalf("after init: mw=%+v gc=%+v", mw, gc)
	}

	store, _ := syncer.LoadStore(dir)
	hist, _ := syncer.LoadHistory(dir)
	sy := &syncer.Syncer{Source: sessions.MyWhoosh(), Dest: sessions.Garmin(), Store: store, History: hist, Days: 10}

	// Garmin not connected yet → run-level error, nothing uploaded.
	if r := sy.RunOnce(context.Background()); r.Error != "Garmin: Login erforderlich" {
		t.Fatalf("run without garmin: %+v", r)
	}

	if err := sessions.LoginGarmin(fakeapi.Email, "wrong"); err == nil {
		t.Fatal("wrong garmin password must fail")
	}
	if err := sessions.LoginGarmin(fakeapi.Email, fakeapi.Password); err != nil {
		t.Fatal(err)
	}

	r := sy.RunOnce(context.Background())
	if r.Uploaded != 1 || r.Duplicates != 1 || r.Failed != 0 || r.Error != "" {
		t.Fatalf("first run: %+v", r)
	}
	ups := api.Uploads()
	if len(ups) != 1 || ups[0].Name != "mywhoosh_a1.fit" {
		t.Fatalf("uploads: %+v", ups)
	}
	fixed, err := fakeapi.DecodeActivity(ups[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	if fixed.FileId.Manufacturer != typedef.ManufacturerGarmin || fixed.Sessions[0].AvgPower != 210 {
		t.Fatalf("uploaded file not fixed: manufacturer=%v avgPower=%d", fixed.FileId.Manufacturer, fixed.Sessions[0].AvgPower)
	}

	// Second run skips both; MyWhoosh token revoked → env re-login.
	api.RevokeMyWhooshToken()
	r = sy.RunOnce(context.Background())
	if r.Skipped != 2 || r.Uploaded != 0 || r.Error != "" {
		t.Fatalf("second run: %+v", r)
	}

	// Restart: everything restored from the data dir, no env needed.
	s2 := syncer.NewSessions(dir, syncer.Credentials{}, syncer.Credentials{})
	s2.Init()
	if mw, gc := s2.Status(); !mw.Connected || !gc.Connected || gc.Account != fakeapi.Email {
		t.Fatalf("after restart: mw=%+v gc=%+v", mw, gc)
	}

	// Revoked without env credentials → login required, token removed.
	api.RevokeMyWhooshToken()
	store2, _ := syncer.LoadStore(dir)
	hist2, _ := syncer.LoadHistory(dir)
	sy2 := &syncer.Syncer{Source: s2.MyWhoosh(), Dest: s2.Garmin(), Store: store2, History: hist2, Days: 10}
	if r := sy2.RunOnce(context.Background()); !strings.HasPrefix(r.Error, "MyWhoosh:") {
		t.Fatalf("revoked run: %+v", r)
	}
	if mw, _ := s2.Status(); mw.Connected {
		t.Fatal("MyWhoosh must be disconnected")
	}
	if _, err := os.Stat(filepath.Join(dir, "mywhoosh_token.json")); !os.IsNotExist(err) {
		t.Fatal("rejected token must be deleted")
	}

	// Nothing stored contains a password.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if strings.Contains(string(data), fakeapi.Password) {
			t.Errorf("password found in %s", e.Name())
		}
	}
	for _, l := range logs {
		if strings.Contains(l, fakeapi.Password) {
			t.Errorf("password in log line %q", l)
		}
	}
}

// A revoked MyWhoosh token during download is handled like during listing.
func TestDownloadWithRevokedToken(t *testing.T) {
	api := fakeapi.Start()
	defer api.Close()
	api.AddActivity("d1", "Ride", time.Now().Add(-time.Hour))
	dir := t.TempDir()
	env := syncer.Credentials{Email: fakeapi.Email, Password: fakeapi.Password}
	s := syncer.NewSessions(dir, env, env)
	s.Init()

	acts, err := s.MyWhoosh().Recent(context.Background(), 10)
	if err != nil || len(acts) != 1 {
		t.Fatalf("recent: %v %v", acts, err)
	}
	api.RevokeMyWhooshToken()
	data, err := s.MyWhoosh().Download(context.Background(), acts[0])
	if err != nil || len(data) == 0 {
		t.Fatalf("download after re-login: %v", err)
	}

	// Without env credentials the download reports login required.
	s2 := syncer.NewSessions(dir, syncer.Credentials{}, syncer.Credentials{})
	s2.Init()
	api.RevokeMyWhooshToken()
	acts[0].ActivityFileID = "" // falls back to the activity ID
	if _, err := s2.MyWhoosh().Download(context.Background(), acts[0]); err == nil || !strings.Contains(err.Error(), "Login erforderlich") {
		t.Fatalf("download without env: %v", err)
	}
	if _, err := s2.MyWhoosh().Download(context.Background(), acts[0]); err == nil {
		t.Fatal("download while disconnected must fail")
	}
	if err := s2.MyWhoosh().Ready(context.Background()); err == nil {
		t.Fatal("Ready while disconnected must fail")
	}
	if _, err := s2.MyWhoosh().Recent(context.Background(), 1); err == nil {
		t.Fatal("Recent while disconnected must fail")
	}
}

// Upload failures through the real Garmin client stay unmarked.
func TestUploadFailureEndToEnd(t *testing.T) {
	api := fakeapi.Start()
	defer api.Close()
	api.AddActivity("f1", "Ride", time.Now().Add(-time.Hour))
	api.SetUploadFailure("f1", true)
	dir := t.TempDir()
	env := syncer.Credentials{Email: fakeapi.Email, Password: fakeapi.Password}
	s := syncer.NewSessions(dir, env, env)
	s.Init()
	store, _ := syncer.LoadStore(dir)
	hist, _ := syncer.LoadHistory(dir)
	sy := &syncer.Syncer{Source: s.MyWhoosh(), Dest: s.Garmin(), Store: store, History: hist, Days: 10}

	if r := sy.RunOnce(context.Background()); r.Failed != 1 || store.IsSynced("f1") {
		t.Fatalf("failing run: %+v", r)
	}
	if h := hist.List(); h[0].Result != syncer.ResultError || !strings.Contains(h[0].Message, "HTTP 500") {
		t.Fatalf("history: %+v", h[0])
	}
	api.SetUploadFailure("f1", false)
	if r := sy.RunOnce(context.Background()); r.Uploaded != 1 {
		t.Fatalf("retry run: %+v", r)
	}
}
