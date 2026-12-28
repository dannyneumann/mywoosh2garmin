package garmin

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeGarmin emulates the consumer file, the SSO login pages, the OAuth
// endpoints and the upload service on one local server.
type fakeGarmin struct {
	t   *testing.T
	srv *httptest.Server

	mu            sync.Mutex
	exchanges     int    // OAuth2 tokens issued
	revoked       string // access token the upload service rejects with 401
	uploads       []string
	uploadStatus  int    // forced upload status
	uploadBody    string // forced upload body
	mfa           bool
	consumerCode  int
	signinNoCSRF  bool
	successNoTick bool
	preauthCode   int
	exchangeCode  int
	exchangeBody  string
	expiresIn     int64
}

func newFakeGarmin(t *testing.T) *fakeGarmin {
	f := &fakeGarmin{t: t, expiresIn: 3600}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /consumer.json", f.consumer)
	mux.HandleFunc("GET /sso/embed", f.embed)
	mux.HandleFunc("GET /sso/signin", f.signinPage)
	mux.HandleFunc("POST /sso/signin", f.signin)
	mux.HandleFunc("GET /oauth-service/oauth/preauthorized", f.preauthorized)
	mux.HandleFunc("POST /oauth-service/oauth/exchange/user/2.0", f.exchange)
	mux.HandleFunc("POST /upload-service/upload", f.upload)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)

	fakeURL = f.srv.URL
	oldC, oldS, oldA := oauthConsumerURL, ssoBaseURL, apiBaseURL
	oauthConsumerURL = f.srv.URL + "/consumer.json"
	ssoBaseURL = func(string) string { return f.srv.URL }
	apiBaseURL = func(string) string { return f.srv.URL }
	t.Cleanup(func() { oauthConsumerURL, ssoBaseURL, apiBaseURL = oldC, oldS, oldA })
	return f
}

// fakeURL is the base URL of the most recent fake server.
var fakeURL string

func apiBaseURL0(*testing.T) string { return fakeURL }

func (f *fakeGarmin) consumer(w http.ResponseWriter, _ *http.Request) {
	if f.consumerCode != 0 {
		w.WriteHeader(f.consumerCode)
		return
	}
	io.WriteString(w, `{"consumer_key":"ck","consumer_secret":"cs"}`)
}

func (f *fakeGarmin) embed(w http.ResponseWriter, _ *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "GARMIN-SSO", Value: "1", Path: "/"})
	io.WriteString(w, "<html>embed</html>")
}

func (f *fakeGarmin) signinPage(w http.ResponseWriter, r *http.Request) {
	if _, err := r.Cookie("GARMIN-SSO"); err != nil {
		f.t.Error("signin page requested without SSO cookie")
	}
	if r.Header.Get("Referer") == "" {
		f.t.Error("signin page requested without Referer")
	}
	if f.signinNoCSRF {
		io.WriteString(w, "<html>no token</html>")
		return
	}
	io.WriteString(w, `<form><input type="hidden" name="_csrf" value="csrf-123"></form>`)
}

func (f *fakeGarmin) signin(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if r.Form.Get("_csrf") != "csrf-123" || r.Header.Get("User-Agent") != ssoUserAgent {
		w.WriteHeader(403)
		return
	}
	switch {
	case r.Form.Get("username") != "g@example.com" || r.Form.Get("password") != "pw":
		io.WriteString(w, "<html><title>GARMIN Authentication Application</title></html>")
	case f.mfa:
		io.WriteString(w, "<html><title>Enter MFA code for login</title></html>")
	case f.successNoTick:
		io.WriteString(w, "<html><title>Success</title></html>")
	default:
		io.WriteString(w, `<html><title>Success</title><script>var u="https://sso.garmin.com/sso/embed?ticket=ST-42-abc";</script></html>`)
	}
}

func oauthSigned(r *http.Request, token string) bool {
	a := r.Header.Get("Authorization")
	return strings.HasPrefix(a, "OAuth ") && strings.Contains(a, `oauth_consumer_key="ck"`) &&
		(token == "" || strings.Contains(a, `oauth_token="`+token+`"`))
}

func (f *fakeGarmin) preauthorized(w http.ResponseWriter, r *http.Request) {
	if f.preauthCode != 0 {
		w.WriteHeader(f.preauthCode)
		io.WriteString(w, "denied")
		return
	}
	if r.URL.Query().Get("ticket") != "ST-42-abc" || !oauthSigned(r, "") {
		w.WriteHeader(401)
		return
	}
	io.WriteString(w, "oauth_token=o1tok&oauth_token_secret=o1sec")
}

func (f *fakeGarmin) exchange(w http.ResponseWriter, r *http.Request) {
	if f.exchangeCode != 0 {
		w.WriteHeader(f.exchangeCode)
		io.WriteString(w, "nope")
		return
	}
	if f.exchangeBody != "" {
		io.WriteString(w, f.exchangeBody)
		return
	}
	if !oauthSigned(r, "o1tok") {
		w.WriteHeader(401)
		return
	}
	f.mu.Lock()
	f.exchanges++
	n := f.exchanges
	f.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]any{
		"access_token": fmt.Sprintf("at-%d", n), "refresh_token": "rt", "token_type": "Bearer",
		"expires_in": f.expiresIn, "refresh_token_expires_in": 7200,
	})
}

func (f *fakeGarmin) upload(w http.ResponseWriter, r *http.Request) {
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if auth == "" || auth == f.revoked {
		w.WriteHeader(401)
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		w.WriteHeader(400)
		return
	}
	data, _ := io.ReadAll(file)
	f.mu.Lock()
	f.uploads = append(f.uploads, hdr.Filename+"="+string(data))
	f.mu.Unlock()
	if f.uploadStatus != 0 {
		w.WriteHeader(f.uploadStatus)
		io.WriteString(w, f.uploadBody)
		return
	}
	w.WriteHeader(201)
	io.WriteString(w, `{"detailedImportResult":{"successes":[{"internalId":1}],"failures":[]}}`)
}
