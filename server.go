package main

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"mime"
	"mywhoosh2garmin/garmin"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mywhoosh2garmin/internal/syncer"
)

//go:embed web
var webFS embed.FS

// Backend is what the HTTP layer needs from the rest of the server.
type Backend interface {
	Status() (mw, gc syncer.ServiceStatus)
	LoginMyWhoosh(email, password string) error
	LoginGarmin(email, password string) error
	SubmitGarminMFA(code string) error
	LogoutMyWhoosh() error
	LogoutGarmin() error
}

// Server serves the dashboard and the JSON API.
type Server struct {
	backend  Backend
	sched    *Scheduler
	history  *syncer.History
	token    string
	interval time.Duration
	days     int
	logf     func(format string, args ...any)
}

type statusResponse struct {
	Version  string               `json:"version"`
	MyWhoosh syncer.ServiceStatus `json:"mywhoosh"`
	Garmin   syncer.ServiceStatus `json:"garmin"`
	Running  bool                 `json:"running"`
	LastRun  *syncer.RunResult    `json:"last_run"`
	NextRun  *time.Time           `json:"next_run"`
	Interval string               `json:"interval"`
	Days     int                  `json:"days"`
}

// Handler returns the complete HTTP handler.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	api.Handle("GET /", http.FileServerFS(static))
	api.HandleFunc("GET /api/status", s.handleStatus)
	api.HandleFunc("GET /api/history", s.handleHistory)
	api.HandleFunc("POST /api/sync", s.handleSync)
	api.HandleFunc("POST /api/login/{svc}", s.handleLogin)
	api.HandleFunc("POST /api/login/garmin/mfa", s.handleGarminMFA)
	api.HandleFunc("POST /api/logout/{svc}", s.handleLogout)

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
	})
	root.Handle("/", securityHeaders(s.requireToken(checkWrite(api))))
	return root
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// requireToken enforces WEB_TOKEN via Basic auth (any user) or Bearer.
func (s *Server) requireToken(next http.Handler) http.Handler {
	if s.token == "" {
		return next
	}
	want := []byte(s.token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got string
		if _, pw, ok := r.BasicAuth(); ok {
			got = pw
		} else if b, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			got = b
		}
		if subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="mywhoosh2garmin", charset="UTF-8"`)
			writeError(w, http.StatusUnauthorized, "Zugriffstoken fehlt oder ist falsch")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// checkWrite blocks cross-site POSTs: a foreign Origin gets 403, and the
// body must be JSON (no plain HTML form can send that cross-site).
func checkWrite(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			host := r.Host
			if fwd := r.Header.Get("X-Forwarded-Host"); fwd != "" {
				host = fwd
			}
			if err != nil || !strings.EqualFold(u.Host, host) {
				writeError(w, http.StatusForbidden, "Anfrage von fremder Herkunft abgelehnt")
				return
			}
		}
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "Content-Type application/json erforderlich")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	mw, gc := s.backend.Status()
	running, last, next := s.sched.State()
	resp := statusResponse{
		Version: version, MyWhoosh: mw, Garmin: gc,
		Running: running, LastRun: last,
		Interval: s.interval.String(), Days: s.days,
	}
	if !next.IsZero() {
		resp.NextRun = &next
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleHistory(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.history.List())
}

func (s *Server) handleSync(w http.ResponseWriter, _ *http.Request) {
	if err := s.sched.Trigger(); err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, ErrRunning) {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "ungültige Anfrage")
		return
	}
	var err error
	svc := r.PathValue("svc")
	switch svc {
	case "mywhoosh":
		err = s.backend.LoginMyWhoosh(strings.TrimSpace(req.Email), req.Password)
	case "garmin":
		err = s.backend.LoginGarmin(strings.TrimSpace(req.Email), req.Password)
	default:
		writeError(w, http.StatusNotFound, "unbekannter Dienst")
		return
	}
	req.Password = ""
	if errors.Is(err, garmin.ErrMFARequired) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "mfa_required": true, "message": err.Error()})
		return
	}
	if err != nil {
		s.logf("Login %s fehlgeschlagen: %v", svc, err)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type mfaRequest struct {
	Code string `json:"code"`
}

func (s *Server) handleGarminMFA(w http.ResponseWriter, r *http.Request) {
	var req mfaRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "ungültige Anfrage")
		return
	}
	if err := s.backend.SubmitGarminMFA(strings.TrimSpace(req.Code)); err != nil {
		s.logf("Garmin-Code abgelehnt: %v", err)
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	var err error
	switch r.PathValue("svc") {
	case "mywhoosh":
		err = s.backend.LogoutMyWhoosh()
	case "garmin":
		err = s.backend.LogoutGarmin()
	default:
		writeError(w, http.StatusNotFound, "unbekannter Dienst")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
