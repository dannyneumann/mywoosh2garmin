package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mywhoosh2garmin/garmin"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mywhoosh2garmin/internal/syncer"
)

const testPassword = "pw-must-never-leak-42"

type fakeBackend struct {
	gcConnected bool
	garminMFA   bool // Garmin login asks for a code (123456)
	mfaPending  bool
	loginErr    error
	logoutErr   error
	logouts     []string
}

func (f *fakeBackend) Status() (syncer.ServiceStatus, syncer.ServiceStatus) {
	return syncer.ServiceStatus{Connected: true, Account: "rider@example.com"},
		syncer.ServiceStatus{Connected: f.gcConnected, MFAPending: f.mfaPending}
}
func (f *fakeBackend) SubmitGarminMFA(code string) error {
	switch {
	case !f.mfaPending:
		return syncer.ErrNoMFAPending
	case code != "123456":
		return garmin.ErrMFACodeInvalid
	}
	f.mfaPending, f.gcConnected = false, true
	return nil
}
func (f *fakeBackend) LoginMyWhoosh(email, pw string) error { return f.login(pw) }
func (f *fakeBackend) LoginGarmin(email, pw string) error {
	if err := f.login(pw); err != nil {
		return err
	}
	if f.garminMFA {
		f.mfaPending = true
		return &garmin.MFAError{}
	}
	f.gcConnected = true
	return nil
}
func (f *fakeBackend) login(pw string) error {
	if f.loginErr != nil {
		return f.loginErr
	}
	if pw != testPassword {
		return errors.New("login failed: \"Sign In\" (check credentials)")
	}
	return nil
}
func (f *fakeBackend) LogoutMyWhoosh() error { f.logouts = append(f.logouts, "mywhoosh"); return nil }
func (f *fakeBackend) LogoutGarmin() error {
	if f.logoutErr != nil {
		return f.logoutErr
	}
	f.logouts = append(f.logouts, "garmin")
	return nil
}

type testEnv struct {
	srv     *httptest.Server
	backend *fakeBackend
	release chan struct{}
	logs    *bytes.Buffer
	history *syncer.History
}

func newTestEnv(t *testing.T, token string) *testEnv {
	t.Helper()
	env := &testEnv{backend: &fakeBackend{}, release: make(chan struct{}), logs: &bytes.Buffer{}}
	logger := log.New(env.logs, "", 0)
	sched := NewScheduler(time.Hour, func(ctx context.Context) syncer.RunResult {
		select {
		case <-env.release:
		case <-ctx.Done():
		}
		return syncer.RunResult{}
	})
	ctx, cancel := context.WithCancel(context.Background())
	sched.Start(ctx)
	env.history = mustHistory(t)
	s := &Server{backend: env.backend, sched: sched, history: env.history,
		token: token, interval: time.Hour, days: 10, logf: logger.Printf}
	env.srv = httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		env.srv.Close()
		cancel()
		sched.Wait()
	})
	return env
}

func (e *testEnv) do(t *testing.T, method, path, body string, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func TestHealthzWithoutToken(t *testing.T) {
	e := newTestEnv(t, "secret-token")
	if resp, _ := e.do(t, "GET", "/healthz", "", nil); resp.StatusCode != 200 {
		t.Fatalf("healthz = %d", resp.StatusCode)
	}
}

func TestTokenProtection(t *testing.T) {
	e := newTestEnv(t, "secret-token")
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"none", nil, 401},
		{"wrong bearer", map[string]string{"Authorization": "Bearer nope"}, 401},
		{"bearer", map[string]string{"Authorization": "Bearer secret-token"}, 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp, body := e.do(t, "GET", "/api/status", "", c.hdr)
			if resp.StatusCode != c.want {
				t.Fatalf("status %d, want %d (%s)", resp.StatusCode, c.want, body)
			}
			if c.want == 401 && !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
				t.Fatal("missing Basic challenge")
			}
		})
	}
	t.Run("basic auth any user", func(t *testing.T) {
		req, _ := http.NewRequest("GET", e.srv.URL+"/", nil)
		req.SetBasicAuth("whoever", "secret-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("basic auth: %v %v", err, resp.StatusCode)
		}
		resp.Body.Close()
	})
}

func TestStatusJSON(t *testing.T) {
	e := newTestEnv(t, "")
	resp, body := e.do(t, "GET", "/api/status", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"account":"rider@example.com"`) || !strings.Contains(body, `"running":true`) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}

func TestSyncConflictWhileRunning(t *testing.T) {
	e := newTestEnv(t, "")
	waitFor(t, func() bool {
		_, b := e.do(t, "GET", "/api/status", "", nil)
		return strings.Contains(b, `"running":true`)
	})
	if resp, _ := e.do(t, "POST", "/api/sync", "{}", nil); resp.StatusCode != 409 {
		t.Fatalf("POST /api/sync during run = %d, want 409", resp.StatusCode)
	}
	close(e.release)
	waitFor(t, func() bool {
		_, b := e.do(t, "GET", "/api/status", "", nil)
		return strings.Contains(b, `"running":false`)
	})
	if resp, _ := e.do(t, "POST", "/api/sync", "{}", nil); resp.StatusCode != 202 {
		t.Fatalf("POST /api/sync when idle = %d, want 202", resp.StatusCode)
	}
}

func TestWriteProtection(t *testing.T) {
	e := newTestEnv(t, "")
	close(e.release)
	t.Run("foreign origin", func(t *testing.T) {
		resp, _ := e.do(t, "POST", "/api/logout/garmin", "{}", map[string]string{"Origin": "https://evil.example"})
		if resp.StatusCode != 403 {
			t.Fatalf("status %d, want 403", resp.StatusCode)
		}
	})
	t.Run("same origin", func(t *testing.T) {
		resp, _ := e.do(t, "POST", "/api/logout/garmin", "{}", map[string]string{"Origin": e.srv.URL})
		if resp.StatusCode != 200 {
			t.Fatalf("status %d, want 200", resp.StatusCode)
		}
	})
	t.Run("form post rejected", func(t *testing.T) {
		resp, _ := e.do(t, "POST", "/api/logout/garmin", "", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if resp.StatusCode != 415 {
			t.Fatalf("status %d, want 415", resp.StatusCode)
		}
	})
	if fmt.Sprint(e.backend.logouts) != "[garmin]" {
		t.Fatalf("logouts %v", e.backend.logouts)
	}
}

func TestLoginNeverLeaksPassword(t *testing.T) {
	e := newTestEnv(t, "")
	close(e.release)

	ok := fmt.Sprintf(`{"email":"g@example.com","password":%q}`, testPassword)
	resp, body := e.do(t, "POST", "/api/login/garmin", ok, nil)
	if resp.StatusCode != 200 || strings.Contains(body, testPassword) {
		t.Fatalf("login ok: %d %s", resp.StatusCode, body)
	}

	bad := `{"email":"g@example.com","password":"wrong-` + testPassword + `"}`
	resp, body = e.do(t, "POST", "/api/login/mywhoosh", bad, nil)
	if resp.StatusCode != 400 || !strings.Contains(body, "check credentials") || strings.Contains(body, testPassword) {
		t.Fatalf("login bad: %d %s", resp.StatusCode, body)
	}

	resp, _ = e.do(t, "POST", "/api/login/strava", ok, nil)
	if resp.StatusCode != 404 {
		t.Fatalf("unknown service = %d", resp.StatusCode)
	}

	_, status := e.do(t, "GET", "/api/status", "", nil)
	for name, s := range map[string]string{"status": status, "logs": e.logs.String()} {
		if strings.Contains(s, testPassword) {
			t.Errorf("password leaked into %s", name)
		}
	}
}

func TestDashboardServed(t *testing.T) {
	e := newTestEnv(t, "")
	resp, body := e.do(t, "GET", "/", "", nil)
	if resp.StatusCode != 200 || !strings.Contains(strings.ToLower(body), "<!doctype html>") {
		t.Fatalf("%d %.80s", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("missing CSP header")
	}
}

func mustHistory(t *testing.T) *syncer.History {
	t.Helper()
	h, err := syncer.LoadHistory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHistoryEndpoint(t *testing.T) {
	e := newTestEnv(t, "")
	close(e.release)
	if resp, body := e.do(t, "GET", "/api/history", "", nil); resp.StatusCode != 200 || strings.TrimSpace(body) != "[]" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
}

func TestLogoutVariants(t *testing.T) {
	e := newTestEnv(t, "")
	close(e.release)
	if resp, _ := e.do(t, "POST", "/api/logout/mywhoosh", "{}", nil); resp.StatusCode != 200 {
		t.Fatalf("logout mywhoosh %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, "POST", "/api/logout/strava", "{}", nil); resp.StatusCode != 404 {
		t.Fatalf("logout unknown %d", resp.StatusCode)
	}
	e.backend.logoutErr = errors.New("disk full")
	if resp, body := e.do(t, "POST", "/api/logout/garmin", "{}", nil); resp.StatusCode != 500 || !strings.Contains(body, "disk full") {
		t.Fatalf("logout error %d %s", resp.StatusCode, body)
	}
}

func TestGarminMFAOverAPI(t *testing.T) {
	e := newTestEnv(t, "")
	close(e.release)
	e.backend.garminMFA = true

	if resp, body := e.do(t, "POST", "/api/login/garmin/mfa", `{"code":"123456"}`, nil); resp.StatusCode != 400 || !strings.Contains(body, "wartet auf einen Code") {
		t.Fatalf("code without login: %d %s", resp.StatusCode, body)
	}
	login := fmt.Sprintf(`{"email":"g@example.com","password":%q}`, testPassword)
	resp, body := e.do(t, "POST", "/api/login/garmin", login, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `"mfa_required":true`) || strings.Contains(body, testPassword) {
		t.Fatalf("login with MFA: %d %s", resp.StatusCode, body)
	}
	if _, status := e.do(t, "GET", "/api/status", "", nil); !strings.Contains(status, `"mfa_pending":true`) {
		t.Fatalf("status: %s", status)
	}
	if resp, body := e.do(t, "POST", "/api/login/garmin/mfa", `{"code":"000000"}`, nil); resp.StatusCode != 400 || !strings.Contains(body, "Code abgelehnt") {
		t.Fatalf("wrong code: %d %s", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "POST", "/api/login/garmin/mfa", `{nope`, nil); resp.StatusCode != 400 {
		t.Fatalf("bad json: %d", resp.StatusCode)
	}
	if resp, body := e.do(t, "POST", "/api/login/garmin/mfa", `{"code":" 123456 "}`, nil); resp.StatusCode != 200 {
		t.Fatalf("right code: %d %s", resp.StatusCode, body)
	}
	if _, status := e.do(t, "GET", "/api/status", "", nil); strings.Contains(status, "mfa_pending") {
		t.Fatalf("status after MFA: %s", status)
	}
	if resp, _ := e.do(t, "POST", "/api/login/garmin/mfa", `{"code":"123456"}`, map[string]string{"Origin": "https://evil.example"}); resp.StatusCode != 403 {
		t.Fatalf("cross-origin code: %d", resp.StatusCode)
	}
}

func TestLoginBadRequest(t *testing.T) {
	e := newTestEnv(t, "")
	close(e.release)
	if resp, _ := e.do(t, "POST", "/api/login/garmin", "{not json", nil); resp.StatusCode != 400 {
		t.Fatalf("bad json %d", resp.StatusCode)
	}
}

func TestOriginEdgeCases(t *testing.T) {
	e := newTestEnv(t, "")
	close(e.release)
	if resp, _ := e.do(t, "POST", "/api/logout/garmin", "{}", map[string]string{"Origin": "http://%zz"}); resp.StatusCode != 403 {
		t.Fatalf("unparsable origin %d", resp.StatusCode)
	}
	// Behind a reverse proxy the public host arrives as X-Forwarded-Host.
	hdr := map[string]string{"Origin": "https://mywoosh2garmin.int.dcld.dev", "X-Forwarded-Host": "mywoosh2garmin.int.dcld.dev"}
	if resp, _ := e.do(t, "POST", "/api/logout/garmin", "{}", hdr); resp.StatusCode != 200 {
		t.Fatalf("proxied same origin %d", resp.StatusCode)
	}
}

func TestSyncWhenSchedulerStopped(t *testing.T) {
	s := &Server{backend: &fakeBackend{}, sched: NewScheduler(time.Hour, nil), history: mustHistory(t), logf: func(string, ...any) {}}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/sync", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("status %d, want 503", resp.StatusCode)
	}
	if running, last, next := s.sched.State(); running || last != nil || !next.IsZero() {
		t.Fatal("unstarted scheduler state")
	}
}
