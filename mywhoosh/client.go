package mywhoosh

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// API endpoints; variables so tests can point them at a local server.
var (
	loginURL       = "https://services.mywhoosh.com/http-service/api/login"
	activitiesBase = "https://service14.mywhoosh.com/v2/"
)

// ErrUnauthorized is returned (wrapped) when MyWhoosh rejects the session token.
var ErrUnauthorized = errors.New("MyWhoosh rejected the session token")

// ErrDeviceVerification is returned when MyWhoosh does not trust this device
// yet (LoginType 6). MyWhoosh then e-mails a confirmation link; after it has
// been opened, a login with the same device ID succeeds.
var ErrDeviceVerification = errors.New("MyWhoosh verlangt eine Bestätigung dieses Geräts: " +
	"Öffne den Link in der E-Mail von MyWhoosh und verbinde dich danach erneut")

// ErrLoggedInElsewhere is returned when MyWhoosh refuses the login because the
// account has an active session on another device (LoginType 4).
var ErrLoggedInElsewhere = errors.New("MyWhoosh meldet, dass das Konto gerade auf einem anderen Gerät angemeldet ist: " +
	"Melde dich dort ab oder versuche es später erneut")

const (
	loginTypeLoggedInElsewhere = 4
	loginTypeDeviceTrust       = 6
	deviceFile                 = "mywhoosh_device.json"
)

// Activity represents a single MyWhoosh ride activity.
type Activity struct {
	ID             string  `json:"id"`
	Name           string  `json:"title"`
	Date           float64 `json:"date"`
	ActivityFileID string  `json:"activityFileId"`
	Distance       float64 `json:"distance,omitempty"`
	RideDuration   string  `json:"rideDuration,omitempty"`
	AvgPower       float64 `json:"watt,omitempty"`
	AvgHR          float64 `json:"heartrate,omitempty"`
	Elevation      float64 `json:"elevation,omitempty"`
	WattPerKg      float64 `json:"wattPerKg,omitempty"`
	RouteName      string  `json:"routeName,omitempty"`
	SportType      string  `json:"sportType,omitempty"`
	StartDatetime  string  `json:"startDatetime,omitempty"`
}

// FormattedDate returns the activity date as a human-readable string.
func (a *Activity) FormattedDate() string {
	// Try parsing startDatetime first (more precise)
	if a.StartDatetime != "" {
		if t, err := time.Parse("2006-01-02T15:04:05.000Z", a.StartDatetime); err == nil {
			return t.Local().Format("Mon 02 Jan 2006 15:04")
		}
	}
	t := time.Unix(int64(a.Date), 0)
	return t.Format("Mon 02 Jan 2006 15:04")
}

// FormattedDuration returns the ride duration as a human-readable string.
func (a *Activity) FormattedDuration() string {
	// rideDuration comes as "01:31:54.000"
	if a.RideDuration == "" {
		return ""
	}
	parts := strings.Split(strings.Split(a.RideDuration, ".")[0], ":")
	if len(parts) == 3 {
		h, m, s := parts[0], parts[1], parts[2]
		if h == "00" {
			return m + "m" + s + "s"
		}
		// Strip leading zero from hours
		if len(h) > 1 && h[0] == '0' {
			h = h[1:]
		}
		return h + "h" + m + "m" + s + "s"
	}
	return a.RideDuration
}

// FormattedDistance returns the distance in km with one decimal.
func (a *Activity) FormattedDistance() string {
	// distance is already in km
	if a.Distance > 0 {
		return fmt.Sprintf("%.1f km", a.Distance)
	}
	return ""
}

// DisplayName returns a useful display name for the activity.
func (a *Activity) DisplayName() string {
	name := a.Name
	if name == "" {
		name = "Activity"
	}
	return name
}

// DateUnix returns the activity date as a Unix timestamp.
func (a *Activity) DateUnix() int64 {
	return int64(a.Date)
}

// Client manages authentication and API calls to MyWhoosh.
type Client struct {
	token      string
	whooshID   string
	deviceID   string
	tokenDir   string
	httpClient *http.Client
}

// cachedToken is the on-disk format for a saved MyWhoosh session.
type cachedToken struct {
	AccessToken string `json:"access_token"`
	WhooshID    string `json:"whoosh_id"`
}

// NewClient creates a new MyWhoosh API client.
// tokenDir is the directory where the session token is cached (e.g. ~/.mywhoosh2garmin/).
func NewClient(tokenDir string) *Client {
	return &Client{
		tokenDir:   tokenDir,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

// Resume tries to restore a cached MyWhoosh session.
// Returns nil if a valid token was loaded, error otherwise.
func (c *Client) Resume() error {
	if c.tokenDir == "" {
		return fmt.Errorf("no token directory")
	}
	data, err := os.ReadFile(filepath.Join(c.tokenDir, "mywhoosh_token.json"))
	if err != nil {
		return fmt.Errorf("no cached session: %w", err)
	}
	var ct cachedToken
	if err := json.Unmarshal(data, &ct); err != nil {
		return fmt.Errorf("parse cached token: %w", err)
	}
	if ct.AccessToken == "" {
		return fmt.Errorf("empty cached token")
	}
	c.token = ct.AccessToken
	c.whooshID = ct.WhooshID
	return nil
}

// Logout forgets the session and deletes the cached token file.
func (c *Client) Logout() error {
	c.token, c.whooshID = "", ""
	if c.tokenDir == "" {
		return nil
	}
	err := os.Remove(filepath.Join(c.tokenDir, "mywhoosh_token.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// DeviceID returns the ID this client logs in with. It is created once and
// kept in the token directory (also across logouts), because MyWhoosh asks
// for an e-mail confirmation whenever it sees an unknown device.
func (c *Client) DeviceID() string {
	if c.deviceID != "" {
		return c.deviceID
	}
	var stored struct {
		DeviceID string `json:"device_id"`
	}
	if c.tokenDir != "" {
		if data, err := os.ReadFile(filepath.Join(c.tokenDir, deviceFile)); err == nil &&
			json.Unmarshal(data, &stored) == nil && stored.DeviceID != "" {
			c.deviceID = stored.DeviceID
			return c.deviceID
		}
	}
	c.deviceID = uuid.New().String()
	if c.tokenDir != "" {
		stored.DeviceID = c.deviceID
		data, _ := json.MarshalIndent(stored, "", "  ")
		os.MkdirAll(c.tokenDir, 0o700)
		os.WriteFile(filepath.Join(c.tokenDir, deviceFile), data, 0o600)
	}
	return c.deviceID
}

// saveToken persists the current session token to disk.
func (c *Client) saveToken() {
	if c.tokenDir == "" {
		return
	}
	os.MkdirAll(c.tokenDir, 0o700)
	ct := cachedToken{AccessToken: c.token, WhooshID: c.whooshID}
	data, _ := json.MarshalIndent(ct, "", "  ")
	os.WriteFile(filepath.Join(c.tokenDir, "mywhoosh_token.json"), data, 0o600)
}

// Login authenticates with MyWhoosh using email and password.
func (c *Client) Login(email, password string) error {
	payload := map[string]interface{}{
		"Username":      email,
		"Password":      password,
		"Platform":      "Android",
		"Action":        1001,
		"CorrelationId": uuid.New().String(),
		"DeviceId":      c.DeviceID(),
		"DeviceName":    "mywhoosh2garmin",
		"Authorization": "",
	}

	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal login payload: %w", err)
	}

	req, err := http.NewRequest("POST", loginURL, strings.NewReader(string(jsonBody)))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("login request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		return fmt.Errorf("login failed (HTTP %d): %s", resp.StatusCode,
			string(body[:min(300, len(body))]))
	}

	var result struct {
		Success      bool   `json:"Success"`
		Message      string `json:"Message"`
		LoginType    int    `json:"LoginType"`
		AccessToken  string `json:"AccessToken"`
		RefreshToken string `json:"RefreshToken"`
		WhooshId     string `json:"WhooshId"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("parse login response: %w", err)
	}

	if !result.Success {
		lower := strings.ToLower(result.Message)
		switch {
		case result.LoginType == loginTypeDeviceTrust || strings.Contains(lower, "device trust"):
			return ErrDeviceVerification
		case result.LoginType == loginTypeLoggedInElsewhere || strings.Contains(lower, "already logged in"):
			return ErrLoggedInElsewhere
		}
		msg := result.Message
		if msg == "" {
			msg = "unknown error"
		}
		return fmt.Errorf("login failed: %s", msg)
	}

	if result.AccessToken == "" {
		return fmt.Errorf("login failed: no access token in response")
	}

	c.token = result.AccessToken
	c.whooshID = result.WhooshId
	c.saveToken()
	return nil
}

// IsAuthenticated returns true if the client has a valid token.
func (c *Client) IsAuthenticated() bool {
	return c.token != ""
}

// GetActivities fetches all activities, paginated. Returns newest first.
func (c *Client) GetActivities() ([]Activity, error) {
	if c.token == "" {
		return nil, fmt.Errorf("not authenticated — login first")
	}

	activitiesURL := activitiesBase + "rider/profile/activities"
	var allActivities []Activity
	page := 1

	for {
		payload := fmt.Sprintf(`{"sortDate":"DESC","page":%d}`, page)

		req, err := http.NewRequest("POST", activitiesURL, strings.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("create request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.token)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("activities request: %w", err)
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()

		if err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}

		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("fetch activities (HTTP %d): %w", resp.StatusCode, ErrUnauthorized)
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("fetch activities failed (HTTP %d): %s",
				resp.StatusCode, string(body[:min(300, len(body))]))
		}

		var result struct {
			Data struct {
				Results    []json.RawMessage `json:"results"`
				TotalPages int               `json:"totalPages"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return nil, fmt.Errorf("parse activities: %w", err)
		}

		for _, rawAct := range result.Data.Results {
			var act Activity
			if err := json.Unmarshal(rawAct, &act); err == nil {
				allActivities = append(allActivities, act)
			}
		}

		if page >= result.Data.TotalPages {
			break
		}
		page++
	}

	return allActivities, nil
}

// GetRecentActivities returns activities from the last N days.
func (c *Client) GetRecentActivities(days int) ([]Activity, error) {
	all, err := c.GetActivities()
	if err != nil {
		return nil, err
	}

	cutoff := time.Now().AddDate(0, 0, -days).Unix()
	var recent []Activity
	for _, a := range all {
		if a.DateUnix() >= cutoff {
			recent = append(recent, a)
		} else {
			// Activities are sorted DESC, so once we pass the cutoff we can stop
			break
		}
	}

	return recent, nil
}

// DownloadFitFile downloads the FIT file for a given activity and returns the raw bytes.
func (c *Client) DownloadFitFile(activityFileID string) ([]byte, error) {
	if c.token == "" {
		return nil, fmt.Errorf("not authenticated — login first")
	}

	downloadURL := activitiesBase + "rider/profile/download-activity-file"
	payload := fmt.Sprintf(`{"fileId":"%s"}`, activityFileID)

	req, err := http.NewRequest("POST", downloadURL, strings.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("download (HTTP %d): %w", resp.StatusCode, ErrUnauthorized)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("download failed (HTTP %d): %s",
			resp.StatusCode, string(body[:min(300, len(body))]))
	}

	// Response contains a pre-signed S3 URL
	var result struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse download response: %w", err)
	}

	if result.Data == "" {
		return nil, fmt.Errorf("no download URL in response")
	}

	// Fetch the actual FIT file from the S3 URL
	fitResp, err := c.httpClient.Get(result.Data)
	if err != nil {
		return nil, fmt.Errorf("fetch FIT file: %w", err)
	}
	defer fitResp.Body.Close()

	fitData, err := io.ReadAll(fitResp.Body)
	if err != nil {
		return nil, fmt.Errorf("read FIT file: %w", err)
	}

	if fitResp.StatusCode >= 400 {
		return nil, fmt.Errorf("FIT download failed (HTTP %d)", fitResp.StatusCode)
	}

	return fitData, nil
}

// SetEndpoints points the client at other API URLs (tests, mirrors) and
// returns a function that restores the previous ones.
func SetEndpoints(login, base string) (restore func()) {
	oldLogin, oldBase := loginURL, activitiesBase
	loginURL, activitiesBase = login, base
	return func() { loginURL, activitiesBase = oldLogin, oldBase }
}
