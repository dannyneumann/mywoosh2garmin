package garmin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const apiUserAgent = "GCM-iOS-5.19.1.2"

// ErrDuplicate is returned (wrapped) when Garmin Connect already has the activity.
var ErrDuplicate = errors.New("duplicate activity (already uploaded to Garmin)")

// LogFn receives informational messages. It discards them by default.
var LogFn = func(format string, args ...any) {}

// Client manages authentication and uploads to Garmin Connect.
type Client struct {
	OAuth1   *OAuth1Token
	OAuth2   *OAuth2Token
	Domain   string
	TokenDir string // directory where tokens are cached
}

// NewClient creates a Client that caches tokens in tokenDir.
func NewClient(tokenDir string) *Client {
	return &Client{
		Domain:   "garmin.com",
		TokenDir: tokenDir,
	}
}

// Resume tries to load cached tokens and refresh if needed.
// Returns nil if a valid session was restored, error otherwise.
func (c *Client) Resume() error {
	if c.TokenDir == "" {
		return fmt.Errorf("no token directory configured")
	}

	oauth1, oauth2, err := LoadTokens(c.TokenDir)
	if err != nil {
		return fmt.Errorf("no cached session: %w", err)
	}

	c.OAuth1 = oauth1
	c.OAuth2 = oauth2
	if oauth1.Domain != "" {
		c.Domain = oauth1.Domain
	}

	// Token still valid
	if !oauth2.Expired() {
		return nil
	}

	// OAuth2 expired — try to refresh using OAuth1 (lasts ~1 year)
	LogFn("Garmin session expired, refreshing")
	if err := c.refreshOAuth2(); err != nil {
		return fmt.Errorf("refresh failed: %w", err)
	}
	return nil
}

// Login performs a fresh SSO login with the given credentials. If the account
// uses two-factor authentication it returns an *MFAError; finish the login
// with CompleteMFA.
func (c *Client) Login(email, password string) error {
	oauth1, oauth2, err := Login(email, password, c.Domain)
	if err != nil {
		return err
	}
	c.useTokens(oauth1, oauth2)
	return nil
}

// CompleteMFA finishes a login that stopped at the MFA step.
func (c *Client) CompleteMFA(ch *MFAChallenge, code string) error {
	oauth1, oauth2, err := ch.Complete(code)
	if err != nil {
		return err
	}
	c.useTokens(oauth1, oauth2)
	return nil
}

func (c *Client) useTokens(oauth1 *OAuth1Token, oauth2 *OAuth2Token) {
	c.OAuth1 = oauth1
	c.OAuth2 = oauth2
	if c.TokenDir != "" {
		if err := SaveTokens(c.TokenDir, oauth1, oauth2); err != nil {
			LogFn("warning: could not cache Garmin tokens: %v", err)
		}
	}
}

// UploadFIT uploads a FIT file from disk to Garmin Connect.
func (c *Client) UploadFIT(filePath string) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	return c.UploadFITBytes(filepath.Base(filePath), data)
}

// UploadFITBytes uploads FIT data to Garmin Connect under the given file name.
// It refreshes the OAuth2 token if it has expired or is rejected once.
// A duplicate activity yields an error wrapping ErrDuplicate.
func (c *Client) UploadFITBytes(name string, data []byte) error {
	if c.OAuth2 == nil {
		return fmt.Errorf("not authenticated")
	}

	if c.OAuth2.Expired() {
		if err := c.refreshOAuth2(); err != nil {
			return fmt.Errorf("token refresh: %w", err)
		}
	}

	status, body, err := c.doUpload(name, data)
	if err != nil {
		return err
	}

	// Retry once on 401 (token might be stale despite not being expired)
	if status == 401 {
		LogFn("Garmin token rejected, refreshing")
		if err := c.refreshOAuth2(); err != nil {
			return fmt.Errorf("token refresh: %w", err)
		}
		status, body, err = c.doUpload(name, data)
		if err != nil {
			return err
		}
	}

	return parseUploadResult(status, body)
}

// refreshOAuth2 exchanges the OAuth1 token for a fresh OAuth2 token.
func (c *Client) refreshOAuth2() error {
	oauth2, err := ExchangeForOAuth2(c.OAuth1)
	if err != nil {
		return err
	}
	c.OAuth2 = oauth2

	// Update cache (only OAuth2, keep OAuth1 as-is)
	if c.TokenDir != "" {
		_ = SaveTokens(c.TokenDir, nil, oauth2)
	}
	return nil
}

// doUpload performs the actual multipart upload and returns status + body.
func (c *Client) doUpload(name string, data []byte) (int, []byte, error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		return 0, nil, err
	}
	if _, err := part.Write(data); err != nil {
		return 0, nil, err
	}
	writer.Close()

	uploadURL := apiBaseURL(c.Domain) + "/upload-service/upload"
	req, err := http.NewRequest("POST", uploadURL, &buf)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", c.OAuth2.Bearer())
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("User-Agent", apiUserAgent)
	req.Header.Set("DI-Backend", fmt.Sprintf("connectapi.%s", c.Domain))
	req.Header.Set("NK", "NT")

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("upload request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}

	return resp.StatusCode, body, nil
}

// parseUploadResult checks the upload response for errors.
func parseUploadResult(status int, body []byte) error {
	if status == 409 {
		return ErrDuplicate
	}
	if status >= 400 {
		return fmt.Errorf("upload failed (HTTP %d): %s", status,
			string(body[:min(300, len(body))]))
	}

	// Check for failures in the detailed result
	var result struct {
		DetailedImportResult struct {
			Failures  []interface{} `json:"failures"`
			Successes []interface{} `json:"successes"`
		} `json:"detailedImportResult"`
	}
	if err := json.Unmarshal(body, &result); err == nil {
		if len(result.DetailedImportResult.Failures) > 0 {
			if strings.Contains(strings.ToLower(fmt.Sprint(result.DetailedImportResult.Failures)), "duplicate") {
				return ErrDuplicate
			}
			return fmt.Errorf("upload reported failures: %v",
				result.DetailedImportResult.Failures)
		}
	}

	return nil
}
