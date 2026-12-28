package mywhoosh

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeMyWhoosh emulates the MyWhoosh login, activity and download endpoints.
type fakeMyWhoosh struct {
	t          *testing.T
	srv        *httptest.Server
	acts       [][]map[string]any // pages
	listStatus int                // non-zero: answer list requests with this status
	dlStatus   int
	s3Status   int
	loginBody  string // overrides the login response
	loginCode  int
	devices    []string // DeviceId of every login request
	listCalls  atomic.Int32
}

func newFake(t *testing.T) *fakeMyWhoosh {
	f := &fakeMyWhoosh{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login", f.login)
	mux.HandleFunc("POST /v2/rider/profile/activities", f.list)
	mux.HandleFunc("POST /v2/rider/profile/download-activity-file", f.download)
	mux.HandleFunc("GET /s3/{id}", f.s3)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)

	oldLogin, oldBase := loginURL, activitiesBase
	loginURL, activitiesBase = f.srv.URL+"/login", f.srv.URL+"/v2/"
	t.Cleanup(func() { loginURL, activitiesBase = oldLogin, oldBase })
	return f
}

func (f *fakeMyWhoosh) login(w http.ResponseWriter, r *http.Request) {
	var p map[string]any
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		f.t.Errorf("login body: %v", err)
	}
	id, _ := p["DeviceId"].(string)
	if p["DeviceName"] != "mywhoosh2garmin" {
		f.t.Errorf("DeviceName = %v", p["DeviceName"])
	}
	f.devices = append(f.devices, id)
	if f.loginCode != 0 {
		w.WriteHeader(f.loginCode)
		io.WriteString(w, `{"error":"boom"}`)
		return
	}
	if f.loginBody != "" {
		io.WriteString(w, f.loginBody)
		return
	}
	if p["Username"] != "rider@example.com" || p["Password"] != "pw" || p["Action"] != float64(1001) {
		io.WriteString(w, `{"Success":false,"Message":"Invalid credentials"}`)
		return
	}
	io.WriteString(w, `{"Success":true,"AccessToken":"tok-1","WhooshId":"w-1"}`)
}

func (f *fakeMyWhoosh) authOK(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer tok-1" {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	return true
}

func (f *fakeMyWhoosh) list(w http.ResponseWriter, r *http.Request) {
	f.listCalls.Add(1)
	if f.listStatus != 0 {
		w.WriteHeader(f.listStatus)
		io.WriteString(w, "nope")
		return
	}
	if !f.authOK(w, r) {
		return
	}
	var p struct {
		SortDate string `json:"sortDate"`
		Page     int    `json:"page"`
	}
	json.NewDecoder(r.Body).Decode(&p)
	if p.SortDate != "DESC" || p.Page < 1 || p.Page > len(f.acts) {
		f.t.Errorf("unexpected list request %+v", p)
		w.WriteHeader(400)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{"results": f.acts[p.Page-1], "totalPages": len(f.acts)},
	})
}

func (f *fakeMyWhoosh) download(w http.ResponseWriter, r *http.Request) {
	if f.dlStatus != 0 {
		w.WriteHeader(f.dlStatus)
		return
	}
	if !f.authOK(w, r) {
		return
	}
	var p struct {
		FileID string `json:"fileId"`
	}
	json.NewDecoder(r.Body).Decode(&p)
	if p.FileID == "empty" {
		io.WriteString(w, `{"data":""}`)
		return
	}
	fmt.Fprintf(w, `{"data":%q}`, f.srv.URL+"/s3/"+p.FileID)
}

func (f *fakeMyWhoosh) s3(w http.ResponseWriter, r *http.Request) {
	if f.s3Status != 0 {
		w.WriteHeader(f.s3Status)
		return
	}
	io.WriteString(w, "FIT:"+r.PathValue("id"))
}

func loggedIn(t *testing.T, dir string) *Client {
	t.Helper()
	c := NewClient(dir)
	if err := c.Login("rider@example.com", "pw"); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLogin(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()

	c := NewClient(dir)
	if c.IsAuthenticated() {
		t.Fatal("fresh client must not be authenticated")
	}
	if err := c.Login("rider@example.com", "wrong"); err == nil || !strings.Contains(err.Error(), "Invalid credentials") {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mywhoosh_token.json")); !os.IsNotExist(err) {
		t.Fatal("failed login must not write a token")
	}

	c = loggedIn(t, dir)
	if !c.IsAuthenticated() {
		t.Fatal("not authenticated after login")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "mywhoosh_token.json"))
	if !strings.Contains(string(data), "tok-1") || strings.Contains(string(data), "pw") {
		t.Fatalf("token file: %s", data)
	}

	for _, tc := range []struct {
		name, body string
		code       int
		want       string
	}{
		{"http error", "", 500, "HTTP 500"},
		{"bad json", "{", 0, "parse login response"},
		{"no message", `{"Success":false}`, 0, "unknown error"},
		{"no token", `{"Success":true}`, 0, "no access token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.loginBody, f.loginCode = tc.body, tc.code
			defer func() { f.loginBody, f.loginCode = "", 0 }()
			if err := NewClient(t.TempDir()).Login("rider@example.com", "pw"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLoginReusesDeviceID(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()

	c := loggedIn(t, dir)
	first := c.DeviceID()
	if len(first) != 36 {
		t.Fatalf("device ID %q is not a UUID", first)
	}
	if err := c.Logout(); err != nil {
		t.Fatal(err)
	}
	loggedIn(t, dir) // new client, same data dir, after logout
	if len(f.devices) != 2 || f.devices[0] != first || f.devices[1] != first {
		t.Fatalf("device IDs sent: %v, want %s twice", f.devices, first)
	}
	info, err := os.Stat(filepath.Join(dir, deviceFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("device file: %v %v", info, err)
	}

	other := NewClient(t.TempDir()).DeviceID()
	if other == first {
		t.Fatal("another data dir must get its own device ID")
	}
	mem := NewClient("")
	if mem.DeviceID() == "" || mem.DeviceID() != mem.DeviceID() {
		t.Fatal("client without data dir must keep its device ID in memory")
	}

	os.WriteFile(filepath.Join(dir, deviceFile), []byte("{"), 0o600)
	if NewClient(dir).DeviceID() == first {
		t.Fatal("a broken device file must be replaced")
	}
}

func TestLoginDeviceChecks(t *testing.T) {
	f := newFake(t)
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"device trust by type", `{"Success":false,"LoginType":6,"Message":"Device trust verification required."}`, ErrDeviceVerification},
		{"device trust by message", `{"Success":false,"Message":"Device trust verification required."}`, ErrDeviceVerification},
		{"other device by type", `{"Success":false,"LoginType":4,"Message":"You are already logged in from another device."}`, ErrLoggedInElsewhere},
		{"other device by message", `{"Success":false,"Message":"You are already logged in from another device."}`, ErrLoggedInElsewhere},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.loginBody = tc.body
			defer func() { f.loginBody = "" }()
			dir := t.TempDir()
			if err := NewClient(dir).Login("rider@example.com", "pw"); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "mywhoosh_token.json")); !os.IsNotExist(err) {
				t.Fatal("refused login must not write a token")
			}
			if _, err := os.Stat(filepath.Join(dir, deviceFile)); err != nil {
				t.Fatal("device ID must be kept even when the login is refused")
			}
		})
	}
}

func TestLoginNetworkError(t *testing.T) {
	old := loginURL
	loginURL = "http://127.0.0.1:1/login"
	defer func() { loginURL = old }()
	if err := NewClient("").Login("a", "b"); err == nil || !strings.Contains(err.Error(), "login request") {
		t.Fatalf("err = %v", err)
	}
}

func TestResumeAndLogout(t *testing.T) {
	newFake(t)
	dir := t.TempDir()

	if err := NewClient("").Resume(); err == nil {
		t.Fatal("Resume without dir must fail")
	}
	if err := NewClient(dir).Resume(); err == nil {
		t.Fatal("Resume without token must fail")
	}
	os.WriteFile(filepath.Join(dir, "mywhoosh_token.json"), []byte("{"), 0o600)
	if err := NewClient(dir).Resume(); err == nil {
		t.Fatal("Resume with broken token must fail")
	}
	os.WriteFile(filepath.Join(dir, "mywhoosh_token.json"), []byte(`{"access_token":""}`), 0o600)
	if err := NewClient(dir).Resume(); err == nil {
		t.Fatal("Resume with empty token must fail")
	}

	loggedIn(t, dir)
	c := NewClient(dir)
	if err := c.Resume(); err != nil || !c.IsAuthenticated() {
		t.Fatalf("Resume: %v", err)
	}
	if err := c.Logout(); err != nil {
		t.Fatal(err)
	}
	if c.IsAuthenticated() {
		t.Fatal("still authenticated after logout")
	}
	if err := c.Logout(); err != nil {
		t.Fatalf("second logout must be a no-op: %v", err)
	}
	if err := NewClient("").Logout(); err != nil {
		t.Fatal(err)
	}
	if err := NewClient(dir).Resume(); err == nil {
		t.Fatal("token file must be gone")
	}
}

func TestGetActivitiesPaginates(t *testing.T) {
	f := newFake(t)
	f.acts = [][]map[string]any{
		{{"id": "1", "title": "A"}, {"id": "2", "title": "B"}},
		{{"id": "3", "title": "C"}, {"id": 4}}, // id of wrong type is skipped
	}
	c := loggedIn(t, t.TempDir())
	acts, err := c.GetActivities()
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 3 || acts[2].ID != "3" || f.listCalls.Load() != 2 {
		t.Fatalf("acts=%+v calls=%d", acts, f.listCalls.Load())
	}
}

func TestGetRecentActivities(t *testing.T) {
	f := newFake(t)
	now := time.Now()
	f.acts = [][]map[string]any{{
		{"id": "new", "date": now.Add(-time.Hour).Unix()},
		{"id": "edge", "date": now.AddDate(0, 0, -2).Add(time.Minute).Unix()},
		{"id": "old", "date": now.AddDate(0, 0, -3).Unix()},
		{"id": "older", "date": now.AddDate(0, 0, -1).Unix()}, // after cutoff in DESC order → ignored
	}}
	acts, err := loggedIn(t, t.TempDir()).GetRecentActivities(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(acts) != 2 || acts[0].ID != "new" || acts[1].ID != "edge" {
		t.Fatalf("got %+v", acts)
	}
}

func TestListErrors(t *testing.T) {
	f := newFake(t)
	f.acts = [][]map[string]any{{}}

	if _, err := NewClient("").GetActivities(); err == nil {
		t.Fatal("unauthenticated list must fail")
	}
	if _, err := NewClient("").GetRecentActivities(1); err == nil {
		t.Fatal("unauthenticated recent must fail")
	}

	c := loggedIn(t, t.TempDir())
	for _, code := range []int{401, 403} {
		f.listStatus = code
		if _, err := c.GetActivities(); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("HTTP %d: err = %v, want ErrUnauthorized", code, err)
		}
	}
	f.listStatus = 500
	if _, err := c.GetActivities(); err == nil || errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("HTTP 500: err = %v", err)
	}
	f.listStatus = 0

	old := activitiesBase
	activitiesBase = "http://127.0.0.1:1/"
	if _, err := c.GetActivities(); err == nil {
		t.Fatal("network error expected")
	}
	activitiesBase = old
}

func TestListBadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "{") }))
	defer srv.Close()
	old := activitiesBase
	activitiesBase = srv.URL + "/"
	defer func() { activitiesBase = old }()
	c := &Client{token: "t", httpClient: http.DefaultClient}
	if _, err := c.GetActivities(); err == nil || !strings.Contains(err.Error(), "parse activities") {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadFitFile(t *testing.T) {
	f := newFake(t)
	if _, err := NewClient("").DownloadFitFile("x"); err == nil {
		t.Fatal("unauthenticated download must fail")
	}
	c := loggedIn(t, t.TempDir())

	data, err := c.DownloadFitFile("file-9")
	if err != nil || string(data) != "FIT:file-9" {
		t.Fatalf("data=%q err=%v", data, err)
	}

	if _, err := c.DownloadFitFile("empty"); err == nil || !strings.Contains(err.Error(), "no download URL") {
		t.Fatalf("empty url: %v", err)
	}

	f.s3Status = 403
	if _, err := c.DownloadFitFile("x"); err == nil || !strings.Contains(err.Error(), "FIT download failed") {
		t.Fatalf("s3 error: %v", err)
	}
	f.s3Status = 0

	for _, code := range []int{401, 403} {
		f.dlStatus = code
		if _, err := c.DownloadFitFile("x"); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("HTTP %d: %v", code, err)
		}
	}
	f.dlStatus = 502
	if _, err := c.DownloadFitFile("x"); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("HTTP 502: %v", err)
	}
	f.dlStatus = 0

	c.token = "other"
	if _, err := c.DownloadFitFile("x"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("wrong token: %v", err)
	}
}

func TestDownloadBadResponses(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }))
	defer srv.Close()
	old := activitiesBase
	activitiesBase = srv.URL + "/"
	defer func() { activitiesBase = old }()
	c := &Client{token: "t", httpClient: http.DefaultClient}

	body = "{"
	if _, err := c.DownloadFitFile("x"); err == nil || !strings.Contains(err.Error(), "parse download response") {
		t.Fatalf("err = %v", err)
	}
	body = `{"data":"http://127.0.0.1:1/file.fit"}`
	if _, err := c.DownloadFitFile("x"); err == nil || !strings.Contains(err.Error(), "fetch FIT file") {
		t.Fatalf("err = %v", err)
	}
	activitiesBase = "http://127.0.0.1:1/"
	if _, err := c.DownloadFitFile("x"); err == nil || !strings.Contains(err.Error(), "download request") {
		t.Fatalf("err = %v", err)
	}
}

func TestActivityFormatting(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.UTC
	defer func() { time.Local = oldLocal }()

	a := Activity{StartDatetime: "2026-12-24T17:30:00.000Z", Date: 0}
	if got := a.FormattedDate(); got != "Thu 24 Dec 2026 17:30" {
		t.Errorf("FormattedDate = %q", got)
	}
	b := Activity{Date: float64(time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC).Unix())}
	if got := b.FormattedDate(); got != "Fri 02 Jan 2026 03:04" {
		t.Errorf("FormattedDate fallback = %q", got)
	}
	if b.DateUnix() != int64(b.Date) {
		t.Error("DateUnix")
	}

	for in, want := range map[string]string{
		"":             "",
		"00:45:07.000": "45m07s",
		"01:31:54.000": "1h31m54s",
		"12:00:00.000": "12h00m00s",
		"weird":        "weird",
	} {
		if got := (&Activity{RideDuration: in}).FormattedDuration(); got != want {
			t.Errorf("FormattedDuration(%q) = %q, want %q", in, got, want)
		}
	}

	if got := (&Activity{Distance: 42.26}).FormattedDistance(); got != "42.3 km" {
		t.Errorf("FormattedDistance = %q", got)
	}
	if (&Activity{}).FormattedDistance() != "" {
		t.Error("zero distance must be empty")
	}
	if (&Activity{}).DisplayName() != "Activity" || (&Activity{Name: "Alpe"}).DisplayName() != "Alpe" {
		t.Error("DisplayName")
	}
}
