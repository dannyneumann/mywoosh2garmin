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
	mfaErr              error // returned by CompleteMFA for any code but 123456
	mfaCodes            []string
}

func (f *fakeGarmin) Resume() error                       { return f.resumeErr }
func (f *fakeGarmin) Login(string, string) error          { *f.logins++; return f.loginErr }
func (f *fakeGarmin) UploadFITBytes(string, []byte) error { return nil }
func (f *fakeGarmin) CompleteMFA(_ *garmin.MFAChallenge, code string) error {
	f.mfaCodes = append(f.mfaCodes, code)
	if code == "123456" {
		return nil
	}
	if f.mfaErr != nil {
		return f.mfaErr
	}
	return garmin.ErrMFACodeInvalid
}

func mfaSessions(t *testing.T, env Credentials) (*Sessions, *fakeGarmin, *time.Time) {
	t.Helper()
	var logins int
	g := &fakeGarmin{resumeErr: errors.New("no token"), loginErr: &garmin.MFAError{Challenge: &garmin.MFAChallenge{}}, logins: &logins}
	s := NewSessions(t.TempDir(), Credentials{}, env)
	now := time.Date(2026, 12, 28, 22, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	s.newGarmin = func(string) garminAPI { return g }
	return s, g, &now
}

func TestGarminMFAFlow(t *testing.T) {
	s, g, _ := mfaSessions(t, Credentials{})
	if err := s.SubmitGarminMFA("123456"); !errors.Is(err, ErrNoMFAPending) {
		t.Fatalf("code without login: %v", err)
	}
	if err := s.LoginGarmin("g@example.com", "pw"); !errors.Is(err, garmin.ErrMFARequired) {
		t.Fatalf("login: %v", err)
	}
	if _, gs := s.Status(); gs.Connected || !gs.MFAPending || gs.Account != "g@example.com" {
		t.Fatalf("status while waiting: %+v", gs)
	}
	if err := s.SubmitGarminMFA("000000"); !errors.Is(err, garmin.ErrMFACodeInvalid) {
		t.Fatalf("wrong code: %v", err)
	}
	if _, gs := s.Status(); !gs.MFAPending {
		t.Fatal("a wrong code must keep the login waiting")
	}
	if err := s.SubmitGarminMFA("123456"); err != nil {
		t.Fatalf("right code: %v", err)
	}
	if _, gs := s.Status(); !gs.Connected || gs.MFAPending || gs.Account != "g@example.com" {
		t.Fatalf("status after MFA: %+v", gs)
	}
	if len(g.mfaCodes) != 2 {
		t.Fatalf("codes sent: %v", g.mfaCodes)
	}
	if err := s.SubmitGarminMFA("123456"); !errors.Is(err, ErrNoMFAPending) {
		t.Fatalf("code after success: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(s.dir, "config.json"))
	if !strings.Contains(string(data), "g@example.com") {
		t.Fatalf("config.json: %s", data)
	}
}

func TestGarminMFAExpires(t *testing.T) {
	s, _, now := mfaSessions(t, Credentials{})
	s.LoginGarmin("g@example.com", "pw")
	*now = now.Add(MFATimeout)
	if _, gs := s.Status(); gs.MFAPending {
		t.Fatal("expired login must not be shown as waiting")
	}
	if err := s.SubmitGarminMFA("123456"); !errors.Is(err, ErrNoMFAPending) {
		t.Fatalf("expired: %v", err)
	}
}

func TestGarminMFAOtherErrorEndsLogin(t *testing.T) {
	s, g, _ := mfaSessions(t, Credentials{})
	g.mfaErr = errors.New("sso mfa: HTTP 500")
	s.LoginGarmin("g@example.com", "pw")
	if err := s.SubmitGarminMFA("1"); err == nil || errors.Is(err, garmin.ErrMFACodeInvalid) {
		t.Fatalf("err = %v", err)
	}
	if err := s.SubmitGarminMFA("123456"); !errors.Is(err, ErrNoMFAPending) {
		t.Fatalf("login must be over after a non-code error: %v", err)
	}
}

func TestGarminMFAFromEnvAndLogout(t *testing.T) {
	var logs []string
	s, _, _ := mfaSessions(t, Credentials{Email: "env@example.com", Password: "pw"})
	s.newMW = func(string) mwAPI {
		var n int
		var o bool
		return &fakeMW{resumeErr: errors.New("x"), logins: &n, loggedOut: &o}
	}
	s.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	s.Init()
	if _, gs := s.Status(); !gs.MFAPending || gs.Account != "env@example.com" {
		t.Fatalf("env login with MFA: %+v", gs)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "Web-UI eingeben") {
		t.Fatalf("logs: %v", logs)
	}
	if err := s.LogoutGarmin(); err != nil {
		t.Fatal(err)
	}
	if err := s.SubmitGarminMFA("123456"); !errors.Is(err, ErrNoMFAPending) {
		t.Fatalf("logout must cancel the waiting login: %v", err)
	}
}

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
