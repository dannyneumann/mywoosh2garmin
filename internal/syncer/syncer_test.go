package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"mywhoosh2garmin/garmin"
	"mywhoosh2garmin/mywhoosh"
)

func validFit(t *testing.T) []byte {
	t.Helper()
	now := time.Now()
	a := filedef.NewActivity()
	a.FileId.SetType(typedef.FileActivity).SetTimeCreated(now).SetManufacturer(typedef.ManufacturerDevelopment)
	for i := 0; i < 3; i++ {
		a.Records = append(a.Records, mesgdef.NewRecord(nil).SetTimestamp(now.Add(time.Duration(i)*time.Second)).SetPower(200))
	}
	a.Sessions = append(a.Sessions, mesgdef.NewSession(nil).SetTimestamp(now).SetStartTime(now))
	a.Activity = mesgdef.NewActivity(nil).SetTimestamp(now).SetNumSessions(1)
	fit := a.ToFIT(nil)
	var buf bytes.Buffer
	if err := encoder.New(&buf).Encode(&fit); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type fakeSource struct {
	readyErr  error
	listErr   error
	acts      []mywhoosh.Activity
	files     map[string][]byte
	downloads []string
}

func (f *fakeSource) Ready(context.Context) error { return f.readyErr }
func (f *fakeSource) Recent(context.Context, int) ([]mywhoosh.Activity, error) {
	return f.acts, f.listErr
}
func (f *fakeSource) Download(_ context.Context, a mywhoosh.Activity) ([]byte, error) {
	f.downloads = append(f.downloads, a.ID)
	data, ok := f.files[a.ID]
	if !ok {
		return nil, errors.New("HTTP 500")
	}
	return data, nil
}

type fakeDest struct {
	readyErr error
	errs     map[string]error // by upload name
	uploads  []string
}

func (f *fakeDest) Ready(context.Context) error { return f.readyErr }
func (f *fakeDest) Upload(_ context.Context, name string, _ []byte) error {
	f.uploads = append(f.uploads, name)
	return f.errs[name]
}

var now = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func act(id string, age time.Duration) mywhoosh.Activity {
	return mywhoosh.Activity{ID: id, Name: "Ride " + id, Date: float64(now.Add(-age).Unix())}
}

func newSyncer(t *testing.T, src *fakeSource, dst *fakeDest) *Syncer {
	dir := t.TempDir()
	return &Syncer{Source: src, Dest: dst, Store: mustStore(t, dir), History: mustHistory(t, dir),
		Days: 10, Now: func() time.Time { return now }}
}

func TestRunOnce(t *testing.T) {
	fit := validFit(t)

	t.Run("new activity uploaded and marked", func(t *testing.T) {
		src := &fakeSource{acts: []mywhoosh.Activity{act("a", time.Hour)}, files: map[string][]byte{"a": fit}}
		dst := &fakeDest{}
		s := newSyncer(t, src, dst)
		r := s.RunOnce(context.Background())
		if r.Finished.IsZero() {
			t.Fatal("Finished not set")
		}
		if r.Uploaded != 1 || r.Failed != 0 || r.Error != "" {
			t.Fatalf("result %+v", r)
		}
		if !s.Store.IsSynced("a") {
			t.Fatal("not marked synced")
		}
		h := s.History.List()
		if len(h) != 1 || h[0].Result != ResultUploaded || h[0].ActivityName != "Ride a" {
			t.Fatalf("history %+v", h)
		}
	})

	t.Run("already synced skipped", func(t *testing.T) {
		src := &fakeSource{acts: []mywhoosh.Activity{act("a", time.Hour)}, files: map[string][]byte{"a": fit}}
		dst := &fakeDest{}
		s := newSyncer(t, src, dst)
		s.Store.MarkSynced("a")
		r := s.RunOnce(context.Background())
		if r.Skipped != 1 || len(src.downloads) != 0 || len(dst.uploads) != 0 {
			t.Fatalf("result %+v downloads=%v uploads=%v", r, src.downloads, dst.uploads)
		}
		if len(s.History.List()) != 0 {
			t.Fatal("no history entry expected for a run without new activities")
		}
	})

	t.Run("older than window ignored", func(t *testing.T) {
		src := &fakeSource{acts: []mywhoosh.Activity{act("old", 11*24*time.Hour)}, files: map[string][]byte{"old": fit}}
		dst := &fakeDest{}
		s := newSyncer(t, src, dst)
		s.RunOnce(context.Background())
		if len(src.downloads) != 0 || len(dst.uploads) != 0 {
			t.Fatal("old activity must not be downloaded or uploaded")
		}
	})

	t.Run("duplicate marked, not an error", func(t *testing.T) {
		src := &fakeSource{acts: []mywhoosh.Activity{act("d", time.Hour)}, files: map[string][]byte{"d": fit}}
		dst := &fakeDest{errs: map[string]error{"mywhoosh_d.fit": garmin.ErrDuplicate}}
		s := newSyncer(t, src, dst)
		r := s.RunOnce(context.Background())
		if r.Duplicates != 1 || r.Failed != 0 || !s.Store.IsSynced("d") {
			t.Fatalf("result %+v", r)
		}
		if s.History.List()[0].Result != ResultDuplicate {
			t.Fatal("expected duplikat entry")
		}
	})

	t.Run("failure isolated and retried later", func(t *testing.T) {
		src := &fakeSource{
			acts:  []mywhoosh.Activity{act("bad", time.Hour), act("dl", 2*time.Hour), act("fix", 3*time.Hour), act("ok", 4*time.Hour)},
			files: map[string][]byte{"bad": fit, "fix": []byte("garbage"), "ok": fit},
		}
		dst := &fakeDest{errs: map[string]error{"mywhoosh_bad.fit": fmt.Errorf("upload failed (HTTP 500)")}}
		s := newSyncer(t, src, dst)
		r := s.RunOnce(context.Background())
		if r.Uploaded != 1 || r.Failed != 3 {
			t.Fatalf("result %+v", r)
		}
		for _, id := range []string{"bad", "dl", "fix"} {
			if s.Store.IsSynced(id) {
				t.Errorf("%s must stay unmarked", id)
			}
		}
		var msgs []string
		for _, e := range s.History.List() {
			if e.Result == ResultError {
				msgs = append(msgs, e.Message)
			}
		}
		joined := strings.Join(msgs, "|")
		for _, want := range []string{"Upload:", "Download:", "FIT-Korrektur:"} {
			if !strings.Contains(joined, want) {
				t.Errorf("missing %q in %q", want, joined)
			}
		}
	})

	t.Run("garmin login required", func(t *testing.T) {
		src := &fakeSource{acts: []mywhoosh.Activity{act("a", time.Hour)}, files: map[string][]byte{"a": fit}}
		dst := &fakeDest{readyErr: fmt.Errorf("no token: %w", ErrLoginRequired)}
		s := newSyncer(t, src, dst)
		r := s.RunOnce(context.Background())
		if r.Error != "Garmin: Login erforderlich" || len(dst.uploads) != 0 || r.Finished.IsZero() {
			t.Fatalf("result %+v", r)
		}
		h := s.History.List()
		if len(h) != 1 || h[0].Message != "Garmin: Login erforderlich" || h[0].ActivityID != "" {
			t.Fatalf("history %+v", h)
		}
	})

	t.Run("mywhoosh login required", func(t *testing.T) {
		s := newSyncer(t, &fakeSource{readyErr: ErrLoginRequired}, &fakeDest{})
		if r := s.RunOnce(context.Background()); r.Error != "MyWhoosh: Login erforderlich" {
			t.Fatalf("result %+v", r)
		}
	})

	t.Run("summary line", func(t *testing.T) {
		r := RunResult{Started: now, Finished: now.Add(time.Second), Uploaded: 1, Duplicates: 2, Skipped: 3, Failed: 4}
		want := "hochgeladen=1 duplikat=2 übersprungen=3 fehler=4"
		if !strings.HasPrefix(r.Summary(), want) {
			t.Fatalf("summary %q", r.Summary())
		}
	})
}

func wrapDup() error { return fmt.Errorf("upload: %w", garmin.ErrDuplicate) }

func wrapUnauthorized(err error) error { return fmt.Errorf("%v: %w", err, mywhoosh.ErrUnauthorized) }
