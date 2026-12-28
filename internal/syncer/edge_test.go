package syncer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mywhoosh2garmin/mywhoosh"
)

func skipIfRoot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores file permissions")
	}
}

func readOnlyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	return dir
}

func TestWriteFileAtomicErrors(t *testing.T) {
	skipIfRoot(t)
	if err := writeFileAtomic("/dev/null/x/file", []byte("x")); err == nil {
		t.Fatal("uncreatable dir must fail")
	}
	if err := writeFileAtomic(filepath.Join(readOnlyDir(t), "f"), []byte("x")); err == nil {
		t.Fatal("read-only dir must fail")
	}
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "target"), 0o700)
	os.WriteFile(filepath.Join(dir, "target", "keep"), nil, 0o600)
	if err := writeFileAtomic(filepath.Join(dir, "target"), []byte("x")); err == nil {
		t.Fatal("renaming over a non-empty directory must fail")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp file left behind: %v", entries)
	}
}

func TestStoreAndHistoryWriteErrors(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	s := mustStore(t, dir)
	h := mustHistory(t, dir)
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	if err := s.MarkSynced("x"); err == nil {
		t.Fatal("MarkSynced into read-only dir must fail")
	}
	if err := h.Add(Entry{Result: ResultUploaded}); err == nil {
		t.Fatal("History.Add into read-only dir must fail")
	}
}

func TestLoadEdgeCases(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "synced.json"), []byte("null"), 0o600)
	if s := mustStore(t, dir); s.IsSynced("x") {
		t.Fatal("null store must be empty")
	}
	if err := mustStore(t, dir).MarkSynced("y"); err != nil {
		t.Fatalf("store loaded from null must be writable: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "synced.json"), []byte("["), 0o600)
	if _, err := LoadStore(dir); err == nil {
		t.Fatal("corrupt store must fail")
	}

	// A history file larger than MaxHistory is trimmed on load.
	h := mustHistory(t, dir)
	for i := 0; i < MaxHistory; i++ {
		h.entries = append(h.entries, Entry{ActivityID: "x"})
	}
	h.Add(Entry{ActivityID: "last"})
	h.entries = append(h.entries, Entry{ActivityID: "extra"})
	data := []byte("[")
	for i := range h.entries {
		if i > 0 {
			data = append(data, ',')
		}
		data = append(data, []byte(`{"activity_id":"`+h.entries[i].ActivityID+`","result":"hochgeladen"}`)...)
	}
	data = append(data, ']')
	os.WriteFile(filepath.Join(dir, "history.json"), data, 0o600)
	got := mustHistory(t, dir).List()
	if len(got) != MaxHistory || got[0].ActivityID != "extra" {
		t.Fatalf("trim on load: len=%d first=%s", len(got), got[0].ActivityID)
	}
	if e := got[0]; e.Time.IsZero() == false {
		t.Fatalf("time should be zero in fixture, got %v", e.Time)
	}
	h2 := mustHistory(t, t.TempDir())
	h2.Add(Entry{})
	if h2.List()[0].Time.IsZero() {
		t.Fatal("Add must set a timestamp")
	}
}

func TestActivityTime(t *testing.T) {
	if got := ActivityTime(mywhoosh.Activity{StartDatetime: "2026-05-01T10:00:00.000Z"}); !got.Equal(time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("ActivityTime from StartDatetime = %v", got)
	}
	if got := ActivityTime(mywhoosh.Activity{StartDatetime: "garbage", Date: 1000}); got.Unix() != 1000 {
		t.Fatalf("ActivityTime fallback = %v", got)
	}
}

func TestSyncActivityMarkFailure(t *testing.T) {
	skipIfRoot(t)
	dir := t.TempDir()
	store := mustStore(t, dir)
	os.Chmod(dir, 0o500)
	defer os.Chmod(dir, 0o700)
	src := &fakeSource{files: map[string][]byte{"a": validFit(t)}}
	out := SyncActivity(context.Background(), src, &fakeDest{}, store, mywhoosh.Activity{ID: "a"})
	if out.Result != ResultError || !strings.Contains(out.Err.Error(), "Markierung nicht gespeichert") {
		t.Fatalf("outcome %+v", out)
	}
}

func TestRunOnceEdgeCases(t *testing.T) {
	fit := validFit(t)

	t.Run("list error", func(t *testing.T) {
		s := newSyncer(t, &fakeSource{listErr: errors.New("HTTP 502")}, &fakeDest{})
		if r := s.RunOnce(context.Background()); !strings.Contains(r.Error, "MyWhoosh: Aktivitäten laden: HTTP 502") {
			t.Fatalf("%+v", r)
		}
	})

	t.Run("other ready error", func(t *testing.T) {
		s := newSyncer(t, &fakeSource{readyErr: errors.New("boom")}, &fakeDest{})
		if r := s.RunOnce(context.Background()); r.Error != "MyWhoosh: boom" {
			t.Fatalf("%+v", r)
		}
	})

	t.Run("cancelled", func(t *testing.T) {
		src := &fakeSource{acts: []mywhoosh.Activity{act("a", time.Hour)}, files: map[string][]byte{"a": fit}}
		s := newSyncer(t, src, &fakeDest{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if r := s.RunOnce(ctx); r.Error != "abgebrochen" || len(src.downloads) != 0 {
			t.Fatalf("%+v", r)
		}
	})

	t.Run("logs and default clock", func(t *testing.T) {
		var lines []string
		src := &fakeSource{acts: []mywhoosh.Activity{
			{ID: "u", Name: "U", Date: float64(time.Now().Add(-time.Hour).Unix())},
			{ID: "d", Name: "D", Date: float64(time.Now().Add(-2 * time.Hour).Unix())},
			{ID: "e", Name: "E", Date: float64(time.Now().Add(-3 * time.Hour).Unix())},
		}, files: map[string][]byte{"u": fit, "d": fit}}
		dst := &fakeDest{errs: map[string]error{"mywhoosh_d.fit": wrapDup()}}
		dir := t.TempDir()
		s := &Syncer{Source: src, Dest: dst, Store: mustStore(t, dir), History: mustHistory(t, dir), Days: 1,
			Logf: func(f string, a ...any) { lines = append(lines, f) }}
		r := s.RunOnce(context.Background())
		if r.Uploaded != 1 || r.Duplicates != 1 || r.Failed != 1 {
			t.Fatalf("%+v", r)
		}
		joined := strings.Join(lines, "\n")
		for _, want := range []string{"Lauf gestartet", "✓ hochgeladen", "= bereits bei Garmin", "✗ fehler", "Lauf beendet"} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing log %q", want)
			}
		}
	})

	t.Run("history write failure is logged", func(t *testing.T) {
		skipIfRoot(t)
		var lines []string
		dir := t.TempDir()
		s := &Syncer{Source: &fakeSource{readyErr: ErrLoginRequired}, Dest: &fakeDest{},
			Store: mustStore(t, dir), History: mustHistory(t, dir), Days: 1,
			Logf: func(f string, a ...any) { lines = append(lines, f) }}
		os.Chmod(dir, 0o500)
		defer os.Chmod(dir, 0o700)
		s.RunOnce(context.Background())
		if !strings.Contains(strings.Join(lines, "\n"), "Verlauf nicht gespeichert") {
			t.Fatalf("logs: %v", lines)
		}

		os.Chmod(dir, 0o700)
		src := &fakeSource{acts: []mywhoosh.Activity{act("a", time.Hour)}}
		s2 := &Syncer{Source: src, Dest: &fakeDest{}, Store: mustStore(t, dir), History: mustHistory(t, dir), Days: 10,
			Now: func() time.Time { return now }, Logf: func(f string, a ...any) { lines = append(lines, f) }}
		os.Chmod(dir, 0o500)
		lines = nil
		s2.RunOnce(context.Background())
		if !strings.Contains(strings.Join(lines, "\n"), "Verlauf nicht gespeichert") {
			t.Fatalf("activity entry logs: %v", lines)
		}
	})
}

func TestSessionsEdgeCases(t *testing.T) {
	var logins int
	var out bool
	env := Credentials{Email: "a@b.c", Password: "x"}

	t.Run("env login failures", func(t *testing.T) {
		var lines []string
		s := NewSessions(t.TempDir(), env, env)
		s.Logf = func(f string, a ...any) { lines = append(lines, f) }
		s.newMW = func(string) mwAPI {
			return &fakeMW{resumeErr: errors.New("none"), loginErr: errors.New("bad"), logins: &logins, loggedOut: &out}
		}
		s.newGarmin = func(string) garminAPI {
			return &fakeGarmin{resumeErr: errors.New("none"), loginErr: errors.New("bad"), logins: &logins}
		}
		s.Init()
		mw, gc := s.Status()
		if mw.Connected || gc.Connected || mw.Error != "bad" || gc.Error != "bad" {
			t.Fatalf("mw=%+v gc=%+v", mw, gc)
		}
		if len(lines) != 2 {
			t.Fatalf("log lines %v", lines)
		}
	})

	t.Run("login validation and failure", func(t *testing.T) {
		s := NewSessions(t.TempDir(), Credentials{}, Credentials{})
		if err := s.LoginMyWhoosh("", "x"); err == nil {
			t.Fatal("empty email")
		}
		if err := s.LoginGarmin("a", ""); err == nil {
			t.Fatal("empty password")
		}
		s.newMW = func(string) mwAPI { return &fakeMW{loginErr: errors.New("nope"), logins: &logins, loggedOut: &out} }
		if err := s.LoginMyWhoosh("a", "b"); err == nil || err.Error() != "nope" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("config file", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"mywhoosh_email":"gui@x","garmin_email":"g@x"}`), 0o600)
		s := NewSessions(dir, Credentials{}, Credentials{})
		s.newMW = func(string) mwAPI { return &fakeMW{logins: &logins, loggedOut: &out} }
		s.newGarmin = func(string) garminAPI { return &fakeGarmin{logins: &logins} }
		s.Init()
		if mw, gc := s.Status(); mw.Account != "gui@x" || gc.Account != "g@x" {
			t.Fatalf("accounts from GUI config: %+v %+v", mw, gc)
		}
	})

	t.Run("config write failure is logged", func(t *testing.T) {
		skipIfRoot(t)
		var lines []string
		dir := readOnlyDir(t)
		s := NewSessions(dir, Credentials{}, Credentials{})
		s.Logf = func(f string, a ...any) { lines = append(lines, f) }
		s.newMW = func(string) mwAPI { return &fakeMW{logins: &logins, loggedOut: &out} }
		if err := s.LoginMyWhoosh("a", "b"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(lines, "\n"), "config.json nicht gespeichert") {
			t.Fatalf("logs %v", lines)
		}
	})

	t.Run("logout errors", func(t *testing.T) {
		skipIfRoot(t)
		dir := t.TempDir()
		writeTokens(t, dir)
		s := NewSessions(dir, Credentials{}, Credentials{})
		s.Init()
		os.Chmod(dir, 0o500)
		defer os.Chmod(dir, 0o700)
		if err := s.LogoutMyWhoosh(); err == nil {
			t.Fatal("MyWhoosh logout in read-only dir must fail")
		}
		if err := s.LogoutGarmin(); err == nil {
			t.Fatal("Garmin logout in read-only dir must fail")
		}
		os.Chmod(dir, 0o700)
		s2 := NewSessions(t.TempDir(), Credentials{}, Credentials{})
		if err := s2.LogoutMyWhoosh(); err != nil {
			t.Fatalf("logout while disconnected: %v", err)
		}
	})

	t.Run("re-login fails", func(t *testing.T) {
		rejected := errors.New("401")
		s := NewSessions(t.TempDir(), env, Credentials{})
		calls := 0
		s.newMW = func(string) mwAPI {
			calls++
			if calls == 1 {
				return &fakeMW{logins: &logins, loggedOut: &out, listErrs: []error{wrapUnauthorized(rejected)}}
			}
			return &fakeMW{loginErr: errors.New("down"), logins: &logins, loggedOut: &out}
		}
		s.Init()
		if _, err := s.MyWhoosh().Recent(context.Background(), 1); !errors.Is(err, ErrLoginRequired) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("someone logged in meanwhile", func(t *testing.T) {
		s := NewSessions(t.TempDir(), Credentials{}, Credentials{})
		old := &fakeMW{logins: &logins, loggedOut: &out}
		fresh := &fakeMW{logins: &logins, loggedOut: &out}
		s.mw = fresh
		got, err := s.mwRejected(old)
		if err != nil || got != fresh {
			t.Fatalf("got %v err %v", got, err)
		}
	})

	t.Run("garmin dest", func(t *testing.T) {
		s := NewSessions(t.TempDir(), Credentials{}, Credentials{})
		if err := s.Garmin().Upload(context.Background(), "a", nil); !errors.Is(err, ErrLoginRequired) {
			t.Fatalf("upload while disconnected: %v", err)
		}
		s.gc = &fakeGarmin{logins: &logins}
		if err := s.Garmin().Ready(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := s.Garmin().Upload(context.Background(), "a", nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCredentialsFromEnvErrors(t *testing.T) {
	t.Setenv("X_EMAIL", "")
	t.Setenv("X_EMAIL_FILE", "/nope")
	if _, err := CredentialsFromEnv("X"); err == nil {
		t.Fatal("unreadable email file must fail")
	}
	t.Setenv("X_EMAIL_FILE", "")
	t.Setenv("X_PASSWORD", "")
	t.Setenv("X_PASSWORD_FILE", "/nope")
	if _, err := CredentialsFromEnv("X"); err == nil {
		t.Fatal("unreadable password file must fail")
	}
	t.Setenv("X_PASSWORD_FILE", "")
	if c, err := CredentialsFromEnv("X"); err != nil || c.Set() {
		t.Fatalf("empty env: %+v %v", c, err)
	}
}
