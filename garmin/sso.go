package garmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/dghubble/oauth1"
)

const ssoUserAgent = "com.garmin.android.apps.connectmobile"

// Endpoints; variables so tests can point them at a local server.
var (
	oauthConsumerURL = "https://thegarth.s3.amazonaws.com/oauth_consumer.json"
	ssoBaseURL       = func(domain string) string { return "https://sso." + domain }
	apiBaseURL       = func(domain string) string { return "https://connectapi." + domain }
)

var (
	csrfRe   = regexp.MustCompile(`name="_csrf"\s+value="(.+?)"`)
	titleRe  = regexp.MustCompile(`<title>(.+?)</title>`)
	ticketRe = regexp.MustCompile(`embed\?ticket=([^"]+)"`)
)

// ErrMFARequired is returned (wrapped in *MFAError) when the Garmin account
// uses two-factor authentication. The login continues with MFAChallenge.Complete.
var ErrMFARequired = errors.New("Garmin verlangt den Code der Zwei-Faktor-Anmeldung")

// ErrMFACodeInvalid is returned when Garmin rejects the MFA code. The
// challenge stays usable for another attempt.
var ErrMFACodeInvalid = errors.New("Garmin hat den Code abgelehnt: Bitte prüfen und erneut eingeben")

// MFAError carries the pending login when Garmin asks for an MFA code.
type MFAError struct{ Challenge *MFAChallenge }

func (e *MFAError) Error() string { return ErrMFARequired.Error() }
func (e *MFAError) Unwrap() error { return ErrMFARequired }

// MFAChallenge is a Garmin SSO login waiting for the MFA code. It keeps the
// SSO cookies, so it must be completed by the same process within a few minutes.
type MFAChallenge struct {
	sess         *ssoSession
	consumer     *oauthConsumer
	domain       string
	signinParams url.Values
	csrf         string
}

type oauthConsumer struct {
	ConsumerKey    string `json:"consumer_key"`
	ConsumerSecret string `json:"consumer_secret"`
}

// ssoSession tracks cookies and the last response URL (for Referer headers)
// across the multi-step Garmin SSO flow.
type ssoSession struct {
	client  *http.Client
	lastURL string
}

func newSSOSession() *ssoSession {
	jar, _ := cookiejar.New(nil)
	return &ssoSession{
		client: &http.Client{
			Jar:     jar,
			Timeout: 30 * time.Second,
		},
	}
}

func (s *ssoSession) get(reqURL string, useReferer bool) (string, error) {
	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", ssoUserAgent)
	if useReferer && s.lastURL != "" {
		req.Header.Set("Referer", s.lastURL)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	s.lastURL = resp.Request.URL.String()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode,
			string(body[:min(300, len(body))]))
	}
	return string(body), nil
}

func (s *ssoSession) post(reqURL string, form url.Values, useReferer bool) (string, error) {
	req, err := http.NewRequest("POST", reqURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", ssoUserAgent)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if useReferer && s.lastURL != "" {
		req.Header.Set("Referer", s.lastURL)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	s.lastURL = resp.Request.URL.String()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode,
			string(body[:min(300, len(body))]))
	}
	return string(body), nil
}

// Login performs the full Garmin SSO login flow and returns OAuth tokens.
func Login(email, password, domain string) (*OAuth1Token, *OAuth2Token, error) {
	if domain == "" {
		domain = "garmin.com"
	}

	// 1. Fetch OAuth consumer credentials from Garmin's S3 bucket
	consumer, err := fetchConsumer()
	if err != nil {
		return nil, nil, fmt.Errorf("fetch consumer: %w", err)
	}

	// 2. Start SSO session with cookie jar
	sess := newSSOSession()

	ssoBase := ssoBaseURL(domain)
	ssoEmbed := ssoBase + "/sso/embed"

	embedParams := url.Values{
		"id":          {"gauth-widget"},
		"embedWidget": {"true"},
		"gauthHost":   {ssoBase + "/sso"},
	}
	signinParams := url.Values{
		"id":                              {"gauth-widget"},
		"embedWidget":                     {"true"},
		"gauthHost":                       {ssoEmbed},
		"service":                         {ssoEmbed},
		"source":                          {ssoEmbed},
		"redirectAfterAccountLoginUrl":    {ssoEmbed},
		"redirectAfterAccountCreationUrl": {ssoEmbed},
	}

	// 3. GET /sso/embed — set cookies
	_, err = sess.get(ssoEmbed+"?"+embedParams.Encode(), false)
	if err != nil {
		return nil, nil, fmt.Errorf("sso embed: %w", err)
	}

	// 4. GET /sso/signin — extract CSRF token
	signinURL := ssoBase + "/sso/signin?" + signinParams.Encode()
	body, err := sess.get(signinURL, true)
	if err != nil {
		return nil, nil, fmt.Errorf("sso signin page: %w", err)
	}

	csrf := csrfRe.FindStringSubmatch(body)
	if csrf == nil {
		return nil, nil, fmt.Errorf("CSRF token not found in signin page")
	}

	// 5. POST /sso/signin — submit credentials
	formData := url.Values{
		"username": {email},
		"password": {password},
		"embed":    {"true"},
		"_csrf":    {csrf[1]},
	}

	body, err = sess.post(
		ssoBase+"/sso/signin?"+signinParams.Encode(),
		formData,
		true,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("sso login: %w", err)
	}

	// 6. Check result title
	title, err := pageTitle(body)
	if err != nil {
		return nil, nil, err
	}
	if strings.Contains(title, "MFA") {
		ch := &MFAChallenge{sess: sess, consumer: consumer, domain: domain, signinParams: signinParams}
		if m := csrfRe.FindStringSubmatch(body); m != nil {
			ch.csrf = m[1]
		} else {
			ch.csrf = csrf[1]
		}
		return nil, nil, &MFAError{Challenge: ch}
	}
	if title != "Success" {
		return nil, nil, fmt.Errorf("login failed: %q (check credentials)", title)
	}
	return finishLogin(consumer, body, domain)
}

// Complete submits the MFA code and finishes the login.
func (ch *MFAChallenge) Complete(code string) (*OAuth1Token, *OAuth2Token, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, nil, ErrMFACodeInvalid
	}
	form := url.Values{
		"mfa-code": {code},
		"embed":    {"true"},
		"_csrf":    {ch.csrf},
		"fromPage": {"setupEnterMfaCode"},
	}
	body, err := ch.sess.post(
		ssoBaseURL(ch.domain)+"/sso/verifyMFA/loginEnterMfaCode?"+ch.signinParams.Encode(),
		form, true,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("sso mfa: %w", err)
	}
	title, err := pageTitle(body)
	if err != nil {
		return nil, nil, err
	}
	if title != "Success" {
		if m := csrfRe.FindStringSubmatch(body); m != nil {
			ch.csrf = m[1] // Garmin shows the code form again
		}
		return nil, nil, ErrMFACodeInvalid
	}
	return finishLogin(ch.consumer, body, ch.domain)
}

func pageTitle(body string) (string, error) {
	m := titleRe.FindStringSubmatch(body)
	if m == nil {
		return "", fmt.Errorf("no title in response — login may have failed")
	}
	return m[1], nil
}

// finishLogin turns the SSO success page into OAuth1 and OAuth2 tokens.
func finishLogin(consumer *oauthConsumer, body, domain string) (*OAuth1Token, *OAuth2Token, error) {
	ticketMatch := ticketRe.FindStringSubmatch(body)
	if ticketMatch == nil {
		return nil, nil, fmt.Errorf("ticket not found in response")
	}
	oauth1Token, err := getOAuth1Token(consumer, ticketMatch[1], domain)
	if err != nil {
		return nil, nil, fmt.Errorf("oauth1 token: %w", err)
	}
	oauth2Token, err := exchangeOAuth2(consumer, oauth1Token, domain)
	if err != nil {
		return nil, nil, fmt.Errorf("oauth2 exchange: %w", err)
	}
	return oauth1Token, oauth2Token, nil
}

// ExchangeForOAuth2 refreshes the OAuth2 token using an existing OAuth1 token.
func ExchangeForOAuth2(oauth1Token *OAuth1Token) (*OAuth2Token, error) {
	consumer, err := fetchConsumer()
	if err != nil {
		return nil, fmt.Errorf("fetch consumer: %w", err)
	}
	domain := oauth1Token.Domain
	if domain == "" {
		domain = "garmin.com"
	}
	return exchangeOAuth2(consumer, oauth1Token, domain)
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

func fetchConsumer() (*oauthConsumer, error) {
	resp, err := http.Get(oauthConsumerURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("consumer fetch HTTP %d", resp.StatusCode)
	}
	var c oauthConsumer
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		return nil, err
	}
	return &c, nil
}

func getOAuth1Token(consumer *oauthConsumer, ticket, domain string) (*OAuth1Token, error) {
	// OAuth1 signed with consumer-only (empty token)
	config := oauth1.NewConfig(consumer.ConsumerKey, consumer.ConsumerSecret)
	token := oauth1.NewToken("", "")
	httpClient := config.Client(context.Background(), token)
	httpClient.Timeout = 30 * time.Second

	apiBase := apiBaseURL(domain)
	loginURL := ssoBaseURL(domain) + "/sso/embed"
	reqURL := fmt.Sprintf(
		"%s/oauth-service/oauth/preauthorized?ticket=%s&login-url=%s&accepts-mfa-tokens=true",
		apiBase, url.QueryEscape(ticket), url.QueryEscape(loginURL),
	)

	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", ssoUserAgent)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("preauthorized HTTP %d: %s", resp.StatusCode,
			string(body[:min(300, len(body))]))
	}

	values, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, fmt.Errorf("parse oauth1 response: %w", err)
	}

	return &OAuth1Token{
		OAuthToken:       values.Get("oauth_token"),
		OAuthTokenSecret: values.Get("oauth_token_secret"),
		MFAToken:         values.Get("mfa_token"),
		MFAExpiration:    values.Get("mfa_expiration_timestamp"),
		Domain:           domain,
	}, nil
}

func exchangeOAuth2(consumer *oauthConsumer, oauth1Token *OAuth1Token, domain string) (*OAuth2Token, error) {
	// OAuth1 signed with consumer + token
	config := oauth1.NewConfig(consumer.ConsumerKey, consumer.ConsumerSecret)
	token := oauth1.NewToken(oauth1Token.OAuthToken, oauth1Token.OAuthTokenSecret)
	httpClient := config.Client(context.Background(), token)
	httpClient.Timeout = 30 * time.Second

	reqURL := apiBaseURL(domain) + "/oauth-service/oauth/exchange/user/2.0"

	var bodyContent string
	if oauth1Token.MFAToken != "" {
		bodyContent = "mfa_token=" + url.QueryEscape(oauth1Token.MFAToken)
	}

	req, err := http.NewRequest("POST", reqURL, strings.NewReader(bodyContent))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", ssoUserAgent)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("exchange HTTP %d: %s", resp.StatusCode,
			string(respBody[:min(300, len(respBody))]))
	}

	// Parse the exchange response (contains expires_in but not expires_at)
	var raw struct {
		Scope                 string `json:"scope"`
		Jti                   string `json:"jti"`
		TokenType             string `json:"token_type"`
		AccessToken           string `json:"access_token"`
		RefreshToken          string `json:"refresh_token"`
		ExpiresIn             int64  `json:"expires_in"`
		RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
	}
	if err := json.Unmarshal(respBody, &raw); err != nil {
		return nil, fmt.Errorf("parse oauth2: %w", err)
	}

	now := time.Now().Unix()
	return &OAuth2Token{
		Scope:                 raw.Scope,
		Jti:                   raw.Jti,
		TokenType:             raw.TokenType,
		AccessToken:           raw.AccessToken,
		RefreshToken:          raw.RefreshToken,
		ExpiresIn:             raw.ExpiresIn,
		ExpiresAt:             now + raw.ExpiresIn,
		RefreshTokenExpiresIn: raw.RefreshTokenExpiresIn,
		RefreshTokenExpiresAt: now + raw.RefreshTokenExpiresIn,
	}, nil
}

// SetEndpoints points SSO, API and the OAuth consumer file at base (tests,
// mirrors) and returns a function that restores the previous endpoints.
func SetEndpoints(consumerURL, base string) (restore func()) {
	oldC, oldS, oldA := oauthConsumerURL, ssoBaseURL, apiBaseURL
	oauthConsumerURL = consumerURL
	ssoBaseURL = func(string) string { return base }
	apiBaseURL = func(string) string { return base }
	return func() { oauthConsumerURL, ssoBaseURL, apiBaseURL = oldC, oldS, oldA }
}
