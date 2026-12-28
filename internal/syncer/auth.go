package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"mywhoosh2garmin/garmin"
	"mywhoosh2garmin/mywhoosh"
)

// EnvOrFile returns $name, or the trimmed content of the file named by
// $name_FILE (Docker/Compose secrets). Empty if neither is set.
func EnvOrFile(name string) (string, error) {
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	path := os.Getenv(name + "_FILE")
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s_FILE: %w", name, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// Credentials are an account's login data. They are only kept in memory.
type Credentials struct {
	Email    string
	Password string
}

// Set reports whether both email and password are present.
func (c Credentials) Set() bool { return c.Email != "" && c.Password != "" }

// CredentialsFromEnv reads <PREFIX>_EMAIL and <PREFIX>_PASSWORD (each also as _FILE).
func CredentialsFromEnv(prefix string) (Credentials, error) {
	email, err := EnvOrFile(prefix + "_EMAIL")
	if err != nil {
		return Credentials{}, err
	}
	pw, err := EnvOrFile(prefix + "_PASSWORD")
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{Email: email, Password: pw}, nil
}

// mwAPI is the part of mywhoosh.Client the sessions use.
type mwAPI interface {
	Resume() error
	Login(email, password string) error
	Logout() error
	GetRecentActivities(days int) ([]mywhoosh.Activity, error)
	DownloadFitFile(fileID string) ([]byte, error)
}

// garminAPI is the part of garmin.Client the sessions use.
type garminAPI interface {
	Resume() error
	Login(email, password string) error
	CompleteMFA(ch *garmin.MFAChallenge, code string) error
	UploadFITBytes(name string, data []byte) error
}

// MFATimeout is how long a Garmin login waits for the MFA code.
const MFATimeout = 10 * time.Minute

// ErrNoMFAPending is returned when an MFA code arrives without a login
// waiting for it (never started, expired or already finished).
var ErrNoMFAPending = errors.New("Keine Garmin-Anmeldung wartet auf einen Code: Bitte E-Mail und Passwort erneut eingeben")

// pendingMFA is a Garmin login waiting for the MFA code.
type pendingMFA struct {
	client  garminAPI
	ch      *garmin.MFAChallenge
	email   string
	expires time.Time
}

// ServiceStatus is the connection state of one service.
type ServiceStatus struct {
	Connected bool   `json:"connected"`
	Account   string `json:"account,omitempty"`
	Error     string `json:"error,omitempty"`
	// MFAPending: a Garmin login waits for the two-factor code.
	MFAPending bool `json:"mfa_pending,omitempty"`
}

// accountConfig matches the former desktop app's config.json.
type accountConfig struct {
	MyWhooshEmail string `json:"mywhoosh_email"`
	GarminEmail   string `json:"garmin_email"`
}

// Sessions owns the MyWhoosh and Garmin sessions stored in a data directory.
// Passwords are never written to disk; only the services' session tokens are.
type Sessions struct {
	dir   string
	mwEnv Credentials
	gEnv  Credentials
	Logf  func(format string, args ...any)

	newMW     func(dir string) mwAPI
	newGarmin func(dir string) garminAPI
	now       func() time.Time

	mu    sync.Mutex
	mw    mwAPI // nil = not connected
	mwErr string
	gc    garminAPI // nil = not connected
	gErr  string
	gMFA  *pendingMFA
	cfg   accountConfig
}

// NewSessions creates sessions for dir. mwEnv/gEnv are optional credentials
// from the environment, used only when no valid token exists.
func NewSessions(dir string, mwEnv, gEnv Credentials) *Sessions {
	s := &Sessions{
		dir:       dir,
		mwEnv:     mwEnv,
		gEnv:      gEnv,
		newMW:     func(dir string) mwAPI { return mywhoosh.NewClient(dir) },
		newGarmin: func(dir string) garminAPI { return garmin.NewClient(dir) },
		now:       time.Now,
	}
	if data, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		_ = json.Unmarshal(data, &s.cfg)
	}
	return s
}

func (s *Sessions) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Sessions) saveConfig() {
	data, _ := json.MarshalIndent(s.cfg, "", "  ")
	if err := writeFileAtomic(filepath.Join(s.dir, "config.json"), data); err != nil {
		s.logf("config.json nicht gespeichert: %v", err)
	}
}

// Init restores cached sessions and logs in with environment credentials
// where no valid token exists.
func (s *Sessions) Init() {
	s.mu.Lock()
	defer s.mu.Unlock()

	mw := s.newMW(s.dir)
	switch {
	case mw.Resume() == nil:
		s.mw, s.mwErr = mw, ""
		s.logf("MyWhoosh: Session aus %s wiederhergestellt", s.dir)
	case s.mwEnv.Set():
		if err := mw.Login(s.mwEnv.Email, s.mwEnv.Password); err != nil {
			s.mwErr = err.Error()
			s.logf("MyWhoosh: Login mit Umgebungsvariablen fehlgeschlagen: %v", err)
		} else {
			s.mw, s.mwErr = mw, ""
			s.cfg.MyWhooshEmail = s.mwEnv.Email
			s.saveConfig()
			s.logf("MyWhoosh: mit Umgebungsvariablen eingeloggt")
		}
	default:
		s.mwErr = ErrLoginRequired.Error()
		s.logf("MyWhoosh: Login erforderlich")
	}

	gc := s.newGarmin(s.dir)
	switch err := gc.Resume(); {
	case err == nil:
		s.gc, s.gErr = gc, ""
		s.logf("Garmin: Session aus %s wiederhergestellt", s.dir)
	case s.gEnv.Set():
		if err := gc.Login(s.gEnv.Email, s.gEnv.Password); err != nil {
			s.gErr = err.Error()
			if s.holdMFA(gc, s.gEnv.Email, err) {
				s.logf("Garmin: Code der Zwei-Faktor-Anmeldung in der Web-UI eingeben")
			} else {
				s.logf("Garmin: Login mit Umgebungsvariablen fehlgeschlagen: %v", err)
			}
		} else {
			s.gc, s.gErr = gc, ""
			s.cfg.GarminEmail = s.gEnv.Email
			s.saveConfig()
			s.logf("Garmin: mit Umgebungsvariablen eingeloggt")
		}
	default:
		s.gErr = ErrLoginRequired.Error()
		s.logf("Garmin: Login erforderlich (%v)", err)
	}
}

// Status returns the state of both services.
func (s *Sessions) Status() (mw, gc ServiceStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mw = ServiceStatus{Connected: s.mw != nil, Error: s.mwErr}
	if mw.Connected {
		mw.Account = s.cfg.MyWhooshEmail
	}
	gc = ServiceStatus{Connected: s.gc != nil, Error: s.gErr}
	if gc.Connected {
		gc.Account = s.cfg.GarminEmail
	}
	if p := s.gMFA; p != nil && s.now().Before(p.expires) {
		gc.MFAPending, gc.Account = true, p.email
	}
	return mw, gc
}

// LoginMyWhoosh logs in with the given credentials. On failure the existing
// session stays untouched. The password is not stored.
func (s *Sessions) LoginMyWhoosh(email, password string) error {
	if email == "" || password == "" {
		return errors.New("E-Mail und Passwort erforderlich")
	}
	c := s.newMW(s.dir)
	if err := c.Login(email, password); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mw, s.mwErr = c, ""
	s.cfg.MyWhooshEmail = email
	s.saveConfig()
	s.logf("MyWhoosh: eingeloggt als %s", email)
	return nil
}

// LoginGarmin logs in with the given credentials. On failure the existing
// session stays untouched. The password is not stored.
func (s *Sessions) LoginGarmin(email, password string) error {
	if email == "" || password == "" {
		return errors.New("E-Mail und Passwort erforderlich")
	}
	c := s.newGarmin(s.dir)
	if err := c.Login(email, password); err != nil {
		s.mu.Lock()
		if s.holdMFA(c, email, err) {
			s.logf("Garmin: Code der Zwei-Faktor-Anmeldung angefordert für %s", email)
		}
		s.mu.Unlock()
		return err
	}
	s.connectGarmin(c, email)
	return nil
}

// SubmitGarminMFA finishes a Garmin login that waits for the two-factor code.
// After a wrong code the login keeps waiting until MFATimeout.
func (s *Sessions) SubmitGarminMFA(code string) error {
	s.mu.Lock()
	p := s.gMFA
	if p != nil && !s.now().Before(p.expires) {
		s.gMFA, p = nil, nil
	}
	s.mu.Unlock()
	if p == nil {
		return ErrNoMFAPending
	}
	if err := p.client.CompleteMFA(p.ch, code); err != nil {
		if !errors.Is(err, garmin.ErrMFACodeInvalid) {
			s.mu.Lock()
			if s.gMFA == p {
				s.gMFA = nil
			}
			s.mu.Unlock()
		}
		return err
	}
	s.connectGarmin(p.client, p.email)
	return nil
}

// holdMFA keeps the login if err asks for an MFA code. s.mu must be held.
func (s *Sessions) holdMFA(c garminAPI, email string, err error) bool {
	var mfa *garmin.MFAError
	if !errors.As(err, &mfa) {
		return false
	}
	s.gMFA = &pendingMFA{client: c, ch: mfa.Challenge, email: email, expires: s.now().Add(MFATimeout)}
	return true
}

func (s *Sessions) connectGarmin(c garminAPI, email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gc, s.gErr, s.gMFA = c, "", nil
	s.cfg.GarminEmail = email
	s.saveConfig()
	s.logf("Garmin: eingeloggt als %s", email)
}

// LogoutMyWhoosh deletes the MyWhoosh token.
func (s *Sessions) LogoutMyWhoosh() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.mw
	if c == nil {
		c = s.newMW(s.dir)
	}
	if err := c.Logout(); err != nil {
		return err
	}
	s.mw, s.mwErr = nil, ErrLoginRequired.Error()
	s.logf("MyWhoosh: abgemeldet")
	return nil
}

// LogoutGarmin deletes the Garmin tokens.
func (s *Sessions) LogoutGarmin() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := garmin.DeleteTokens(s.dir); err != nil {
		return err
	}
	s.gc, s.gErr, s.gMFA = nil, ErrLoginRequired.Error(), nil
	s.logf("Garmin: abgemeldet")
	return nil
}

// MyWhoosh returns the session as an ActivitySource.
func (s *Sessions) MyWhoosh() ActivitySource { return mwSource{s} }

// Garmin returns the session as a Destination.
func (s *Sessions) Garmin() Destination { return garminDest{s} }

func (s *Sessions) mwClient() mwAPI {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mw
}

// mwRejected handles a token MyWhoosh refused: re-login with environment
// credentials if available, otherwise mark the service as login required.
func (s *Sessions) mwRejected(rejected mwAPI) (mwAPI, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mw != rejected && s.mw != nil {
		return s.mw, nil // someone logged in meanwhile
	}
	if s.mwEnv.Set() {
		c := s.newMW(s.dir)
		if err := c.Login(s.mwEnv.Email, s.mwEnv.Password); err == nil {
			s.mw, s.mwErr = c, ""
			s.logf("MyWhoosh: Token abgelehnt, neu eingeloggt")
			return c, nil
		} else {
			s.logf("MyWhoosh: erneuter Login fehlgeschlagen: %v", err)
		}
	}
	_ = rejected.Logout()
	s.mw, s.mwErr = nil, ErrLoginRequired.Error()
	return nil, fmt.Errorf("Token abgelehnt: %w", ErrLoginRequired)
}

type mwSource struct{ s *Sessions }

func (m mwSource) Ready(context.Context) error {
	if m.s.mwClient() == nil {
		return ErrLoginRequired
	}
	return nil
}

func (m mwSource) Recent(_ context.Context, days int) ([]mywhoosh.Activity, error) {
	c := m.s.mwClient()
	if c == nil {
		return nil, ErrLoginRequired
	}
	acts, err := c.GetRecentActivities(days)
	if errors.Is(err, mywhoosh.ErrUnauthorized) {
		if c, err = m.s.mwRejected(c); err != nil {
			return nil, err
		}
		acts, err = c.GetRecentActivities(days)
	}
	return acts, err
}

func (m mwSource) Download(_ context.Context, a mywhoosh.Activity) ([]byte, error) {
	c := m.s.mwClient()
	if c == nil {
		return nil, ErrLoginRequired
	}
	id := a.ActivityFileID
	if id == "" {
		id = a.ID
	}
	data, err := c.DownloadFitFile(id)
	if errors.Is(err, mywhoosh.ErrUnauthorized) {
		if c, err = m.s.mwRejected(c); err != nil {
			return nil, err
		}
		data, err = c.DownloadFitFile(id)
	}
	return data, err
}

type garminDest struct{ s *Sessions }

func (g garminDest) client() garminAPI {
	g.s.mu.Lock()
	defer g.s.mu.Unlock()
	return g.s.gc
}

func (g garminDest) Ready(context.Context) error {
	if g.client() == nil {
		return ErrLoginRequired
	}
	return nil
}

func (g garminDest) Upload(_ context.Context, name string, data []byte) error {
	c := g.client()
	if c == nil {
		return ErrLoginRequired
	}
	return c.UploadFITBytes(name, data)
}
