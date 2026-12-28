// Package fakeapi runs local stand-ins for the MyWhoosh and Garmin Connect
// APIs, for integration tests of the sync service. It is not used in production.
package fakeapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"mywhoosh2garmin/garmin"
	"mywhoosh2garmin/mywhoosh"
)

// Credentials accepted by both fake services.
const (
	Email    = "rider@example.com"
	Password = "correct-horse"
)

// Upload is one file received by the fake Garmin upload service.
type Upload struct {
	Name string
	Data []byte
}

// Server is a combined fake MyWhoosh + Garmin backend.
type Server struct {
	*httptest.Server

	mu         sync.Mutex
	activities []mywhoosh.Activity
	files      map[string][]byte // activityFileId → FIT bytes
	uploads    []Upload
	duplicates map[string]bool // upload names answered with 409
	failUpload map[string]bool // upload names answered with 500
	mwToken    string          // currently valid MyWhoosh token
	issued     int
	restore    func()
}

// Start runs the fake and points the mywhoosh and garmin packages at it
// until Close is called.
func Start() *Server {
	s := &Server{files: map[string][]byte{}, duplicates: map[string]bool{}, failUpload: map[string]bool{}}
	mux := http.NewServeMux()
	// MyWhoosh
	mux.HandleFunc("POST /mw/login", s.mwLogin)
	mux.HandleFunc("POST /mw/v2/rider/profile/activities", s.mwList)
	mux.HandleFunc("POST /mw/v2/rider/profile/download-activity-file", s.mwDownload)
	mux.HandleFunc("GET /mw/s3/{id}", s.mwS3)
	// Garmin
	mux.HandleFunc("GET /g/consumer.json", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"consumer_key":"ck","consumer_secret":"cs"}`)
	})
	mux.HandleFunc("GET /g/sso/embed", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })
	mux.HandleFunc("GET /g/sso/signin", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `<input name="_csrf" value="c1">`)
	})
	mux.HandleFunc("POST /g/sso/signin", s.gSignin)
	mux.HandleFunc("GET /g/oauth-service/oauth/preauthorized", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "oauth_token=o1&oauth_token_secret=s1")
	})
	mux.HandleFunc("POST /g/oauth-service/oauth/exchange/user/2.0", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"access_token": "g-at", "expires_in": 3600, "refresh_token_expires_in": 7200})
	})
	mux.HandleFunc("POST /g/upload-service/upload", s.gUpload)
	s.Server = httptest.NewServer(mux)

	restoreMW := mywhoosh.SetEndpoints(s.URL+"/mw/login", s.URL+"/mw/v2/")
	restoreG := garmin.SetEndpoints(s.URL+"/g/consumer.json", s.URL+"/g")
	s.restore = func() { restoreMW(); restoreG() }
	return s
}

// Close stops the server and restores the real endpoints.
func (s *Server) Close() {
	s.Server.Close()
	s.restore()
}

// AddActivity publishes an activity with a sample FIT file.
func (s *Server) AddActivity(id, name string, start time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activities = append(s.activities, mywhoosh.Activity{
		ID: id, Name: name, ActivityFileID: "file-" + id,
		Date: float64(start.Unix()), StartDatetime: start.UTC().Format("2006-01-02T15:04:05.000Z"),
	})
	sort.Slice(s.activities, func(i, j int) bool { return s.activities[i].Date > s.activities[j].Date }) // newest first, like MyWhoosh
	s.files["file-"+id] = SampleFIT(start)
}

// SetDuplicate makes Garmin answer uploads of the activity with 409.
func (s *Server) SetDuplicate(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.duplicates["mywhoosh_"+id+".fit"] = true
}

// SetUploadFailure makes Garmin answer uploads of the activity with 500.
func (s *Server) SetUploadFailure(id string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failUpload["mywhoosh_"+id+".fit"] = fail
}

// RevokeMyWhooshToken invalidates the current MyWhoosh session token.
func (s *Server) RevokeMyWhooshToken() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mwToken = ""
}

// Uploads returns the files Garmin accepted (not duplicates or failures).
func (s *Server) Uploads() []Upload {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Upload(nil), s.uploads...)
}

func (s *Server) mwLogin(w http.ResponseWriter, r *http.Request) {
	var p struct{ Username, Password string }
	json.NewDecoder(r.Body).Decode(&p)
	if p.Username != Email || p.Password != Password {
		io.WriteString(w, `{"Success":false,"Message":"Invalid username or password"}`)
		return
	}
	s.mu.Lock()
	s.issued++
	s.mwToken = fmt.Sprintf("mw-tok-%d", s.issued)
	tok := s.mwToken
	s.mu.Unlock()
	fmt.Fprintf(w, `{"Success":true,"AccessToken":%q,"WhooshId":"w1"}`, tok)
}

func (s *Server) mwAuthorized(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mwToken != "" && r.Header.Get("Authorization") == "Bearer "+s.mwToken
}

func (s *Server) mwList(w http.ResponseWriter, r *http.Request) {
	if !s.mwAuthorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	acts := append([]mywhoosh.Activity(nil), s.activities...)
	s.mu.Unlock()
	json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"results": acts, "totalPages": 1}})
}

func (s *Server) mwDownload(w http.ResponseWriter, r *http.Request) {
	if !s.mwAuthorized(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var p struct {
		FileID string `json:"fileId"`
	}
	json.NewDecoder(r.Body).Decode(&p)
	fmt.Fprintf(w, `{"data":%q}`, s.URL+"/mw/s3/"+p.FileID)
}

func (s *Server) mwS3(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	data, ok := s.files[r.PathValue("id")]
	s.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Write(data)
}

func (s *Server) gSignin(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if r.Form.Get("username") != Email || r.Form.Get("password") != Password {
		io.WriteString(w, "<title>GARMIN Authentication Application</title>")
		return
	}
	io.WriteString(w, `<title>Success</title> "https://sso.garmin.com/sso/embed?ticket=ST-1"`)
}

func (s *Server) gUpload(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer g-at") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	data, _ := io.ReadAll(f)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.duplicates[hdr.Filename]:
		w.WriteHeader(http.StatusConflict)
	case s.failUpload[hdr.Filename]:
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "internal error")
	default:
		s.uploads = append(s.uploads, Upload{Name: hdr.Filename, Data: data})
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"detailedImportResult":{"successes":[{}],"failures":[]}}`)
	}
}

// SampleFIT returns a small MyWhoosh-like activity: records with power,
// heart rate, cadence and temperature, and a session without averages.
func SampleFIT(start time.Time) []byte {
	a := filedef.NewActivity()
	a.FileId.SetType(typedef.FileActivity).SetTimeCreated(start).SetManufacturer(typedef.ManufacturerDevelopment)
	for i := 0; i < 5; i++ {
		a.Records = append(a.Records, mesgdef.NewRecord(nil).
			SetTimestamp(start.Add(time.Duration(i)*time.Second)).
			SetPower(210).SetHeartRate(140).SetCadence(88).SetTemperature(30))
	}
	a.Sessions = append(a.Sessions, mesgdef.NewSession(nil).SetTimestamp(start.Add(5*time.Second)).SetStartTime(start))
	a.Activity = mesgdef.NewActivity(nil).SetTimestamp(start.Add(5 * time.Second)).SetNumSessions(1)
	fit := a.ToFIT(nil)
	var buf bytes.Buffer
	if err := encoder.New(&buf).Encode(&fit); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// DecodeActivity decodes FIT bytes, for assertions on uploaded files.
func DecodeActivity(data []byte) (*filedef.Activity, error) {
	lis := filedef.NewListener()
	defer lis.Close()
	if _, err := decoder.New(bytes.NewReader(data), decoder.WithMesgListener(lis), decoder.WithBroadcastOnly()).Decode(); err != nil {
		return nil, err
	}
	a, ok := lis.File().(*filedef.Activity)
	if !ok {
		return nil, fmt.Errorf("not an activity: %T", lis.File())
	}
	return a, nil
}
