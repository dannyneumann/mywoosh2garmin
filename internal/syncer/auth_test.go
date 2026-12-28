package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mywhoosh2garmin/garmin"
	"mywhoosh2garmin/mywhoosh"
)

func writeTokens(t *testing.T, dir string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, "mywhoosh_token.json"), []byte(`{"access_token":"mw-tok","whoosh_id":"1"}`), 0o600)
	exp := time.Now().Add(time.Hour).Unix()
	if err := garmin.SaveTokens(dir,
		&garmin.OAuth1Token{OAuthToken: "o1", OAuthTokenSecret: "s"},
		&garmin.OAuth2Token{AccessToken: "o2", ExpiresAt: exp, RefreshTokenExpiresAt: exp}); err != nil {
		t.Fatal(err)
	}
}

func TestResumeFromDataDir(t *testing.T) {
	dir := t.TempDir()
	writeTokens(t, dir)
	s := NewSessions(dir, Credentials{}, Credentials{})
	s.Init()
	mw, gc := s.Status()
	if !mw.Connected || !gc.Connected {
		t.Fatalf("expected both connected: mw=%+v gc=%+v", mw, gc)
	}
}

func TestNoTokensNoEnvLoginRequired(t *testing.T) {
	s := NewSessions(t.TempDir(), Credentials{}, Credentials{})
	s.Init()
	mw, gc := s.Status()
	if mw.Connected || gc.Connected || gc.Error != "Login erforderlich" {
		t.Fatalf("mw=%+v gc=%+v", mw, gc)
	}
	if err := s.Garmin().Ready(context.Background()); !errors.Is(err, ErrLoginRequired) {
		t.Fatalf("Ready = %v", err)
	}
}

// fakeMW counts logins and can reject the token.
type fakeMW struct {
	resumeErr error
	loginErr  error
	logins    *int
	listErrs  []error // returned by successive GetRecentActivities calls
	loggedOut *bool
}

func (f *fakeMW) Resume() error                          { return f.resumeErr }
func (f *fakeMW) Login(string, string) error             { *f.logins++; return f.loginErr }
func (f *fakeMW) Logout() error                          { *f.loggedOut = true; return nil }
func (f *fakeMW) DownloadFitFile(string) ([]byte, error) { return nil, nil }
func (f *fakeMW) GetRecentActivities(int) ([]mywhoosh.Activity, error) {
	if len(f.listErrs) == 0 {
		return nil, nil
	}
	err := f.listErrs[0]
	f.listErrs = f.listErrs[1:]
	return nil, err
}

type fakeGarmin struct {
	resumeErr, loginErr error
	logins              *int
}

func (f *fakeGarmin) Resume() error                       { return f.resumeErr }
func (f *fakeGarmin) Login(string, string) error          { *f.logins++; return f.loginErr }
func (f *fakeGarmin) UploadFITBytes(string, []byte) error { return nil }

func TestEnvLoginOnlyWithoutToken(t *testing.T) {
	env := Credentials{Email: "a@b.c", Password: "secret"}
	for _, tc := range []struct {
		name       string
		resumeErr  error
		wantLogins int
	}{
		{"token present", nil, 0},
		{"no token", errors.New("no cached session"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mwLogins, gLogins int
			var out bool
			s := NewSessions(t.TempDir(), env, env)
			s.newMW = func(string) mwAPI { return &fakeMW{resumeErr: tc.resumeErr, logins: &mwLogins, loggedOut: &out} }
			s.newGarmin = func(string) garminAPI { return &fakeGarmin{resumeErr: tc.resumeErr, logins: &gLogins} }
			s.Init()
			if mwLogins != tc.wantLogins || gLogins != tc.wantLogins {
				t.Fatalf("logins mw=%d garmin=%d, want %d", mwLogins, gLogins, tc.wantLogins)
			}
			mw, gc := s.Status()
			if !mw.Connected || !gc.Connected {
				t.Fatalf("mw=%+v gc=%+v", mw, gc)
			}
		})
	}
}

func TestFailedLoginKeepsExistingSession(t *testing.T) {
	var logins int
	s := NewSessions(t.TempDir(), Credentials{}, Credentials{})
	s.newGarmin = func(string) garminAPI { return &fakeGarmin{logins: &logins} }
	s.Init() // resume succeeds → connected
	s.newGarmin = func(string) garminAPI { return &fakeGarmin{logins: &logins, loginErr: garmin.ErrMFARequired} }
	err := s.LoginGarmin("x@y.z", "wrong")
	if !errors.Is(err, garmin.ErrMFARequired) {
		t.Fatalf("err = %v", err)
	}
	if _, gc := s.Status(); !gc.Connected {
		t.Fatal("existing session must survive a failed login")
	}
}

func TestLoginStoresNoPassword(t *testing.T) {
	dir := t.TempDir()
	var logins int
	var out bool
	s := NewSessions(dir, Credentials{}, Credentials{})
	s.newMW = func(string) mwAPI { return &fakeMW{logins: &logins, loggedOut: &out} }
	if err := s.LoginMyWhoosh("rider@example.com", "s3cr3t-pw"); err != nil {
		t.Fatal(err)
	}
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			data, _ := os.ReadFile(p)
			if strings.Contains(string(data), "s3cr3t-pw") {
				t.Errorf("password found in %s", p)
			}
		}
		return nil
	})
	if mw, _ := s.Status(); mw.Account != "rider@example.com" {
		t.Fatalf("account = %q", mw.Account)
	}
}

func TestLogoutDeletesTokens(t *testing.T) {
	dir := t.TempDir()
	writeTokens(t, dir)
	s := NewSessions(dir, Credentials{}, Credentials{})
	s.Init()
	if err := s.LogoutGarmin(); err != nil {
		t.Fatal(err)
	}
	if err := s.LogoutMyWhoosh(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"oauth1_token.json", "oauth2_token.json", "mywhoosh_token.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s still exists", f)
		}
	}
	mw, gc := s.Status()
	if mw.Connected || gc.Connected || gc.Error != "Login erforderlich" {
		t.Fatalf("mw=%+v gc=%+v", mw, gc)
	}
}

func TestRejectedMyWhooshToken(t *testing.T) {
	rejected := fmt.Errorf("HTTP 401: %w", mywhoosh.ErrUnauthorized)

	t.Run("without env: login required", func(t *testing.T) {
		var logins int
		var out bool
		s := NewSessions(t.TempDir(), Credentials{}, Credentials{})
		s.newMW = func(string) mwAPI { return &fakeMW{logins: &logins, loggedOut: &out, listErrs: []error{rejected}} }
		s.Init()
		_, err := s.MyWhoosh().Recent(context.Background(), 10)
		if !errors.Is(err, ErrLoginRequired) {
			t.Fatalf("err = %v", err)
		}
		if mw, _ := s.Status(); mw.Connected || mw.Error != "Login erforderlich" || !out {
			t.Fatalf("status %+v loggedOut=%v", mw, out)
		}
	})

	t.Run("with env: re-login", func(t *testing.T) {
		var logins int
		var out bool
		s := NewSessions(t.TempDir(), Credentials{Email: "a", Password: "b"}, Credentials{})
		first := true
		s.newMW = func(string) mwAPI {
			if first {
				first = false
				return &fakeMW{logins: &logins, loggedOut: &out, listErrs: []error{rejected}}
			}
			return &fakeMW{logins: &logins, loggedOut: &out}
		}
		s.Init()
		if _, err := s.MyWhoosh().Recent(context.Background(), 10); err != nil {
			t.Fatalf("err = %v", err)
		}
		if logins != 1 {
			t.Fatalf("logins = %d, want 1", logins)
		}
	})
}

func TestEnvOrFile(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(secret, []byte("from-file\n"), 0o600)
	t.Setenv("M2G_TEST_PASSWORD_FILE", secret)
	if v, err := EnvOrFile("M2G_TEST_PASSWORD"); err != nil || v != "from-file" {
		t.Fatalf("got %q, %v", v, err)
	}
	t.Setenv("M2G_TEST_PASSWORD", "direct")
	if v, _ := EnvOrFile("M2G_TEST_PASSWORD"); v != "direct" {
		t.Fatalf("direct value must win, got %q", v)
	}
	t.Setenv("M2G_TEST_X_FILE", "/does/not/exist")
	if _, err := EnvOrFile("M2G_TEST_X"); err == nil {
		t.Fatal("expected error for unreadable file")
	}
}
