package syncer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorePersistsAcrossReload(t *testing.T) {
	dir := t.TempDir()
	s := mustStore(t, dir)
	if s.IsSynced("a1") {
		t.Fatal("fresh store must be empty")
	}
	if err := s.MarkSynced("a1"); err != nil {
		t.Fatal(err)
	}
	if !mustStore(t, dir).IsSynced("a1") {
		t.Fatal("synced mark lost after reload")
	}
	assertMode0600(t, filepath.Join(dir, "synced.json"))
}

func TestStoreReadsDesktopFormat(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "synced.json"), []byte(`{"gui-1":"2026-01-01T10:00:00Z"}`), 0o600)
	if !mustStore(t, dir).IsSynced("gui-1") {
		t.Fatal("desktop synced.json not understood")
	}
}

func TestHistoryRingAndOrder(t *testing.T) {
	dir := t.TempDir()
	h := mustHistory(t, dir)
	for i := 0; i < MaxHistory+5; i++ {
		if err := h.Add(Entry{ActivityID: fmt.Sprint(i), Result: ResultUploaded}); err != nil {
			t.Fatal(err)
		}
	}
	got := mustHistory(t, dir).List()
	if len(got) != MaxHistory {
		t.Fatalf("len = %d, want %d", len(got), MaxHistory)
	}
	if got[0].ActivityID != fmt.Sprint(MaxHistory+4) {
		t.Errorf("newest first: got %s", got[0].ActivityID)
	}
	if got[len(got)-1].ActivityID != "5" {
		t.Errorf("oldest kept: got %s, want 5", got[len(got)-1].ActivityID)
	}
	assertMode0600(t, filepath.Join(dir, "history.json"))
}

func assertMode0600(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("%s mode = %o, want 600", path, fi.Mode().Perm())
	}
}

func mustStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := LoadStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustHistory(t *testing.T, dir string) *History {
	t.Helper()
	h, err := LoadHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestLoadRefusesUnreadableOrCorrupt(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "history.json"), []byte("{not json"), 0o600)
	if _, err := LoadHistory(dir); err == nil || !strings.Contains(err.Error(), "beschädigt") {
		t.Fatalf("corrupt history: err = %v", err)
	}
	p := filepath.Join(dir, "synced.json")
	os.WriteFile(p, []byte(`{}`), 0o000)
	if os.Getuid() != 0 { // root can read anything
		if _, err := LoadStore(dir); err == nil || !strings.Contains(err.Error(), "nicht lesbar") {
			t.Fatalf("unreadable store: err = %v", err)
		}
	}
}
