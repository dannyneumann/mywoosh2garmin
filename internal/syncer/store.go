// Package syncer contains the MyWhoosh → Garmin sync workflow:
// download, fix, upload, remember.
package syncer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// writeFileAtomic writes data to path via a temp file and rename, mode 0600.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after successful rename

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Store remembers which activities were synced. The on-disk format
// (synced.json: activity ID → RFC 3339 timestamp) matches the former desktop app.
type Store struct {
	mu       sync.Mutex
	path     string
	uploaded map[string]string
}

// readJSON loads path into v. A missing file is not an error; an
// unreadable or corrupt one is, so it is never silently overwritten.
func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s nicht lesbar (Dateirechte/Besitzer prüfen): %w", path, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s ist beschädigt: %w", path, err)
	}
	return nil
}

// LoadStore reads dir/synced.json; a missing file starts empty.
func LoadStore(dir string) (*Store, error) {
	s := &Store{path: filepath.Join(dir, "synced.json"), uploaded: map[string]string{}}
	if err := readJSON(s.path, &s.uploaded); err != nil {
		return nil, err
	}
	if s.uploaded == nil {
		s.uploaded = map[string]string{}
	}
	return s, nil
}

// IsSynced reports whether the activity was synced before.
func (s *Store) IsSynced(activityID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.uploaded[activityID]
	return ok
}

// MarkSynced records the activity as synced and persists the store.
func (s *Store) MarkSynced(activityID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.uploaded[activityID] = time.Now().Format(time.RFC3339)
	data, err := json.MarshalIndent(s.uploaded, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, data)
}

// Result of processing one activity, as stored in the history.
type Result string

const (
	ResultUploaded  Result = "hochgeladen"
	ResultDuplicate Result = "duplikat"
	ResultError     Result = "fehler"
)

// Entry is one line of the sync history. Run-level errors (for example a
// missing login) have no activity fields.
type Entry struct {
	Time         time.Time `json:"time"`
	ActivityID   string    `json:"activity_id,omitempty"`
	ActivityName string    `json:"activity_name,omitempty"`
	ActivityDate time.Time `json:"activity_date,omitzero"`
	Result       Result    `json:"result"`
	Message      string    `json:"message,omitempty"`
}

// MaxHistory is the number of entries kept in history.json.
const MaxHistory = 500

// History is a persistent ring of the newest MaxHistory entries.
type History struct {
	mu      sync.Mutex
	path    string
	entries []Entry // oldest first
}

// LoadHistory reads dir/history.json; a missing file starts empty.
func LoadHistory(dir string) (*History, error) {
	h := &History{path: filepath.Join(dir, "history.json")}
	if err := readJSON(h.path, &h.entries); err != nil {
		return nil, err
	}
	if len(h.entries) > MaxHistory {
		h.entries = h.entries[len(h.entries)-MaxHistory:]
	}
	return h, nil
}

// Add appends an entry, drops the oldest beyond MaxHistory and persists.
func (h *History) Add(e Entry) error {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entries = append(h.entries, e)
	if len(h.entries) > MaxHistory {
		h.entries = append([]Entry(nil), h.entries[len(h.entries)-MaxHistory:]...)
	}
	data, err := json.MarshalIndent(h.entries, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(h.path, data)
}

// List returns all entries, newest first.
func (h *History) List() []Entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Entry, len(h.entries))
	for i, e := range h.entries {
		out[len(h.entries)-1-i] = e
	}
	return out
}
