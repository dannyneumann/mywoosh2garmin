package garmin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSSOLoginFlow(t *testing.T) {
	f := newFakeGarmin(t)
	o1, o2, err := Login("g@example.com", "pw", "")
	if err != nil {
		t.Fatal(err)
	}
	if o1.OAuthToken != "o1tok" || o1.OAuthTokenSecret != "o1sec" || o1.Domain != "garmin.com" {
		t.Fatalf("oauth1 %+v", o1)
	}
	if o2.AccessToken != "at-1" || o2.Expired() || o2.RefreshExpired() || o2.Bearer() != "Bearer at-1" {
		t.Fatalf("oauth2 %+v", o2)
	}
	if f.exchanges != 1 {
		t.Fatalf("exchanges = %d", f.exchanges)
	}
}

func TestSSOLoginWithMFA(t *testing.T) {
	f := newFakeGarmin(t)
	f.mfa = true
	dir := t.TempDir()
	c := NewClient(dir)

	err := c.Login("g@example.com", "pw")
	var mfa *MFAError
	if !errors.As(err, &mfa) || !errors.Is(err, ErrMFARequired) || mfa.Challenge == nil {
		t.Fatalf("err = %v, want *MFAError", err)
	}
	if err.Error() != ErrMFARequired.Error() {
		t.Fatalf("message %q", err.Error())
	}
	if _, err := os.Stat(filepath.Join(dir, "oauth1_token.json")); !os.IsNotExist(err) {
		t.Fatal("no token may be saved before the code is entered")
	}

	if err := c.CompleteMFA(mfa.Challenge, "  "); !errors.Is(err, ErrMFACodeInvalid) {
		t.Fatalf("empty code: %v", err)
	}
	if err := c.CompleteMFA(mfa.Challenge, "000000"); !errors.Is(err, ErrMFACodeInvalid) {
		t.Fatalf("wrong code: %v", err)
	}
	if err := c.CompleteMFA(mfa.Challenge, " 123456 "); err != nil {
		t.Fatalf("second attempt with the right code: %v", err)
	}
	if f.mfaTries != 2 {
		t.Fatalf("MFA requests = %d, want 2", f.mfaTries)
	}
	o1, o2, err := LoadTokens(dir)
	if err != nil || o1.OAuthToken != "o1tok" || o2.AccessToken != "at-1" {
		t.Fatalf("tokens after MFA: %+v %+v %v", o1, o2, err)
	}
}

func TestSSOMFAErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *fakeGarmin)
		want  string
	}{
		{"endpoint down", func(f *fakeGarmin) { f.mfaCode = 500 }, "sso mfa: HTTP 500"},
		{"no title", func(f *fakeGarmin) { f.mfaNoTitle = true }, "no title"},
		{"ticket rejected", func(f *fakeGarmin) { f.preauthCode = 401 }, "preauthorized HTTP 401"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGarmin(t)
			f.mfa = true
			_, _, err := Login("g@example.com", "pw", "")
			var mfa *MFAError
			if !errors.As(err, &mfa) {
				t.Fatalf("err = %v", err)
			}
			tc.setup(f)
			if _, _, err := mfa.Challenge.Complete("123456"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSSOLoginFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fakeGarmin)
		pw    string
		want  string
		is    error
	}{
		{"wrong password", nil, "nope", "check credentials", nil},
		{"mfa", func(f *fakeGarmin) { f.mfa = true }, "pw", "", ErrMFARequired},
		{"consumer down", func(f *fakeGarmin) { f.consumerCode = 503 }, "pw", "consumer fetch HTTP 503", nil},
		{"no csrf", func(f *fakeGarmin) { f.signinNoCSRF = true }, "pw", "CSRF token not found", nil},
		{"no ticket", func(f *fakeGarmin) { f.successNoTick = true }, "pw", "ticket not found", nil},
		{"preauth denied", func(f *fakeGarmin) { f.preauthCode = 401 }, "pw", "preauthorized HTTP 401", nil},
		{"exchange denied", func(f *fakeGarmin) { f.exchangeCode = 500 }, "pw", "exchange HTTP 500", nil},
		{"exchange bad json", func(f *fakeGarmin) { f.exchangeBody = "{" }, "pw", "parse oauth2", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGarmin(t)
			if tc.setup != nil {
				tc.setup(f)
			}
			_, _, err := Login("g@example.com", tc.pw, "garmin.com")
			if err == nil {
				t.Fatal("expected error")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("err = %v, want %v", err, tc.is)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSSOEndpointErrors(t *testing.T) {
	newFakeGarmin(t)
	oldS := ssoBaseURL
	defer func() { ssoBaseURL = oldS }()

	ssoBaseURL = func(string) string { return "http://127.0.0.1:1" }
	if _, _, err := Login("g@example.com", "pw", ""); err == nil || !strings.Contains(err.Error(), "sso embed") {
		t.Fatalf("err = %v", err)
	}

	s := newSSOSession()
	if _, err := s.get("http://127.0.0.1:1/x", false); err == nil {
		t.Fatal("get: network error expected")
	}
	if _, err := s.post("http://127.0.0.1:1/x", nil, false); err == nil {
		t.Fatal("post: network error expected")
	}
	if _, err := s.get("::bad", false); err == nil {
		t.Fatal("get: bad url expected")
	}
	if _, err := s.post("::bad", nil, false); err == nil {
		t.Fatal("post: bad url expected")
	}
}

func TestSSOHTTPErrors(t *testing.T) {
	f := newFakeGarmin(t)
	s := newSSOSession()
	if _, err := s.get(f.srv.URL+"/missing", false); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("get 404: %v", err)
	}
	if _, err := s.post(f.srv.URL+"/sso/signin", nil, true); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("post 403: %v", err)
	}
}

func TestConsumerErrors(t *testing.T) {
	f := newFakeGarmin(t)
	oauthConsumerURL = f.srv.URL + "/sso/embed" // HTML, not JSON
	if _, err := fetchConsumer(); err == nil {
		t.Fatal("expected JSON error")
	}
	oauthConsumerURL = "http://127.0.0.1:1/c.json"
	if _, err := fetchConsumer(); err == nil {
		t.Fatal("expected network error")
	}
	if _, err := ExchangeForOAuth2(&OAuth1Token{}); err == nil || !strings.Contains(err.Error(), "fetch consumer") {
		t.Fatalf("err = %v", err)
	}
}

func TestOAuthNetworkErrors(t *testing.T) {
	newFakeGarmin(t)
	apiBaseURL = func(string) string { return "http://127.0.0.1:1" }
	c := &oauthConsumer{ConsumerKey: "ck", ConsumerSecret: "cs"}
	if _, err := getOAuth1Token(c, "t", "garmin.com"); err == nil {
		t.Fatal("preauthorized: network error expected")
	}
	if _, err := exchangeOAuth2(c, &OAuth1Token{OAuthToken: "o1tok", MFAToken: "m"}, "garmin.com"); err == nil {
		t.Fatal("exchange: network error expected")
	}
}

func TestTokenFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sub")
	if _, _, err := LoadTokens(dir); err == nil {
		t.Fatal("load without files must fail")
	}
	o1 := &OAuth1Token{OAuthToken: "a", OAuthTokenSecret: "b", Domain: "garmin.cn"}
	o2 := &OAuth2Token{AccessToken: "c", ExpiresAt: 1}
	if err := SaveTokens(dir, o1, o2); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"oauth1_token.json", "oauth2_token.json"} {
		fi, err := os.Stat(filepath.Join(dir, n))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", n, err, fi)
		}
	}
	g1, g2, err := LoadTokens(dir)
	if err != nil || *g1 != *o1 || g2.AccessToken != "c" || !g2.Expired() {
		t.Fatalf("roundtrip: %v %+v %+v", err, g1, g2)
	}
	if err := SaveTokens(dir, nil, &OAuth2Token{AccessToken: "d"}); err != nil {
		t.Fatal(err)
	}
	if g1, g2, _ := LoadTokens(dir); g1.OAuthToken != "a" || g2.AccessToken != "d" {
		t.Fatal("partial save must keep oauth1")
	}

	os.WriteFile(filepath.Join(dir, "oauth2_token.json"), []byte("{"), 0o600)
	if _, _, err := LoadTokens(dir); err == nil {
		t.Fatal("broken oauth2 must fail")
	}
	os.Remove(filepath.Join(dir, "oauth2_token.json"))
	if _, _, err := LoadTokens(dir); err == nil {
		t.Fatal("missing oauth2 must fail")
	}
	os.WriteFile(filepath.Join(dir, "oauth1_token.json"), []byte("{"), 0o600)
	if _, _, err := LoadTokens(dir); err == nil {
		t.Fatal("broken oauth1 must fail")
	}

	if err := DeleteTokens(dir); err != nil {
		t.Fatal(err)
	}
	if err := DeleteTokens(dir); err != nil {
		t.Fatalf("delete twice: %v", err)
	}
	if err := SaveTokens("/dev/null/x", o1, nil); err == nil {
		t.Fatal("save into invalid dir must fail")
	}
	ro := t.TempDir()
	os.Chmod(ro, 0o500)
	defer os.Chmod(ro, 0o700)
	if os.Getuid() != 0 {
		if err := SaveTokens(ro, o1, nil); err == nil {
			t.Fatal("oauth1 save into read-only dir must fail")
		}
		if err := SaveTokens(ro, nil, o2); err == nil {
			t.Fatal("oauth2 save into read-only dir must fail")
		}
		os.Chmod(ro, 0o700)
		os.WriteFile(filepath.Join(ro, "oauth1_token.json"), nil, 0o600)
		os.Mkdir(filepath.Join(ro, "oauth2_token.json"), 0o700)
		os.WriteFile(filepath.Join(ro, "oauth2_token.json", "keep"), nil, 0o600)
		if err := DeleteTokens(ro); err == nil {
			t.Fatal("deleting a non-empty directory must fail")
		}
	}
}

func TestClientLoginResumeUpload(t *testing.T) {
	f := newFakeGarmin(t)
	dir := t.TempDir()

	c := NewClient(dir)
	if err := c.Resume(); err == nil {
		t.Fatal("resume without tokens must fail")
	}
	if err := NewClient("").Resume(); err == nil {
		t.Fatal("resume without dir must fail")
	}
	if err := c.UploadFITBytes("a.fit", []byte("x")); err == nil {
		t.Fatal("upload before login must fail")
	}
	if err := c.Login("g@example.com", "wrong"); err == nil {
		t.Fatal("wrong password must fail")
	}
	if err := c.Login("g@example.com", "pw"); err != nil {
		t.Fatal(err)
	}

	// Resume from the cached, still valid token: no new exchange.
	c2 := NewClient(dir)
	if err := c2.Resume(); err != nil || c2.OAuth2.AccessToken != "at-1" || f.exchanges != 1 {
		t.Fatalf("resume: %v token=%v exchanges=%d", err, c2.OAuth2, f.exchanges)
	}

	if err := c2.UploadFITBytes("ride.fit", []byte("FIT")); err != nil {
		t.Fatal(err)
	}
	if f.uploads[0] != "ride.fit=FIT" {
		t.Fatalf("uploads %v", f.uploads)
	}

	// Token rejected once → refresh and retry.
	f.revoked = "at-1"
	if err := c2.UploadFITBytes("retry.fit", []byte("R")); err != nil {
		t.Fatalf("retry after 401: %v", err)
	}
	if c2.OAuth2.AccessToken != "at-2" || f.exchanges != 2 {
		t.Fatalf("after refresh: %s exchanges=%d", c2.OAuth2.AccessToken, f.exchanges)
	}
	if g1, g2, _ := LoadTokens(dir); g1.OAuthToken != "o1tok" || g2.AccessToken != "at-2" {
		t.Fatal("refreshed token must be cached, oauth1 kept")
	}

	// Duplicate and failure answers.
	f.uploadStatus, f.uploadBody = 409, `{}`
	if err := c2.UploadFITBytes("dup.fit", []byte("D")); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	f.uploadStatus, f.uploadBody = 0, ""

	// From disk.
	p := filepath.Join(t.TempDir(), "disk.fit")
	os.WriteFile(p, []byte("DISK"), 0o600)
	if err := c2.UploadFIT(p); err != nil {
		t.Fatal(err)
	}
	if last := f.uploads[len(f.uploads)-1]; last != "disk.fit=DISK" {
		t.Fatalf("last upload %q", last)
	}
	if err := c2.UploadFIT(filepath.Join(t.TempDir(), "missing.fit")); err == nil {
		t.Fatal("missing file must fail")
	}
}

func TestClientExpiredTokens(t *testing.T) {
	f := newFakeGarmin(t)
	dir := t.TempDir()
	expired := &OAuth2Token{AccessToken: "old", ExpiresAt: time.Now().Add(-time.Minute).Unix()}
	SaveTokens(dir, &OAuth1Token{OAuthToken: "o1tok", OAuthTokenSecret: "o1sec", Domain: "garmin.com"}, expired)

	var logs []string
	LogFn = func(format string, args ...any) { logs = append(logs, format) }
	defer func() { LogFn = func(string, ...any) {} }()

	// Resume refreshes an expired OAuth2 token.
	c := NewClient(dir)
	if err := c.Resume(); err != nil || c.OAuth2.AccessToken != "at-1" {
		t.Fatalf("resume refresh: %v %v", err, c.OAuth2)
	}
	if len(logs) == 0 {
		t.Fatal("refresh should be logged")
	}

	// Upload refreshes when the token expired in the meantime.
	c.OAuth2.ExpiresAt = time.Now().Add(-time.Second).Unix()
	if err := c.UploadFITBytes("a.fit", []byte("x")); err != nil || c.OAuth2.AccessToken != "at-2" {
		t.Fatalf("upload refresh: %v %s", err, c.OAuth2.AccessToken)
	}

	// Refresh failures surface.
	f.exchangeCode = 500
	c.OAuth2.ExpiresAt = 0
	if err := c.UploadFITBytes("a.fit", []byte("x")); err == nil || !strings.Contains(err.Error(), "token refresh") {
		t.Fatalf("expired + refresh error: %v", err)
	}
	c.OAuth2 = &OAuth2Token{AccessToken: "at-2", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	f.revoked = "at-2"
	if err := c.UploadFITBytes("a.fit", []byte("x")); err == nil || !strings.Contains(err.Error(), "token refresh") {
		t.Fatalf("401 + refresh error: %v", err)
	}
	SaveTokens(dir, nil, expired)
	if err := NewClient(dir).Resume(); err == nil || !strings.Contains(err.Error(), "refresh failed") {
		t.Fatalf("resume + refresh error: %v", err)
	}
}

func TestClientLoginCacheWarning(t *testing.T) {
	newFakeGarmin(t)
	var logged string
	LogFn = func(format string, args ...any) { logged = format }
	defer func() { LogFn = func(string, ...any) {} }()
	c := NewClient("/dev/null/cannot")
	if err := c.Login("g@example.com", "pw"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged, "could not cache") {
		t.Fatalf("logged %q", logged)
	}
	if err := NewClient("").Login("g@example.com", "pw"); err != nil {
		t.Fatal(err)
	}
}

func TestUploadNetworkError(t *testing.T) {
	newFakeGarmin(t)
	apiBaseURL = func(string) string { return "http://127.0.0.1:1" }
	c := &Client{OAuth2: &OAuth2Token{AccessToken: "x", ExpiresAt: time.Now().Add(time.Hour).Unix()}, Domain: "garmin.com"}
	if err := c.UploadFITBytes("a.fit", []byte("x")); err == nil || !strings.Contains(err.Error(), "upload request") {
		t.Fatalf("err = %v", err)
	}
	apiBaseURL = func(string) string { return "::bad" }
	if err := c.UploadFITBytes("a.fit", []byte("x")); err == nil {
		t.Fatal("bad url must fail")
	}
}

func TestExchangeDefaultsDomain(t *testing.T) {
	newFakeGarmin(t)
	var gotDomain string
	apiBaseURL = func(d string) string { gotDomain = d; return apiBaseURL0(t) }
	o2, err := ExchangeForOAuth2(&OAuth1Token{OAuthToken: "o1tok", OAuthTokenSecret: "o1sec"})
	if err != nil || o2.AccessToken != "at-1" || gotDomain != "garmin.com" {
		t.Fatalf("o2=%v err=%v domain=%q", o2, err, gotDomain)
	}
}
