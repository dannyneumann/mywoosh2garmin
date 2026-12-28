package syncer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"mywhoosh2garmin/garmin"
	"mywhoosh2garmin/internal/fitfix"
	"mywhoosh2garmin/mywhoosh"
)

// ErrLoginRequired marks a service without a usable session.
var ErrLoginRequired = errors.New("Login erforderlich")

// Downloader fetches the raw FIT file of an activity.
type Downloader interface {
	Download(ctx context.Context, a mywhoosh.Activity) ([]byte, error)
}

// Uploader sends a fixed FIT file to Garmin Connect. A duplicate must be
// reported as an error wrapping garmin.ErrDuplicate.
type Uploader interface {
	Upload(ctx context.Context, name string, data []byte) error
}

// ActivitySource is the MyWhoosh side of a sync run.
type ActivitySource interface {
	Downloader
	// Ready returns an error wrapping ErrLoginRequired without a session.
	Ready(ctx context.Context) error
	// Recent lists activities of the last days days, newest first.
	Recent(ctx context.Context, days int) ([]mywhoosh.Activity, error)
}

// Destination is the Garmin side of a sync run.
type Destination interface {
	Uploader
	// Ready returns an error wrapping ErrLoginRequired without a session.
	Ready(ctx context.Context) error
}

// Outcome is the result of syncing one activity.
type Outcome struct {
	Result Result
	Err    error // set when Result is ResultError
}

// ActivityTime returns the start time of an activity.
func ActivityTime(a mywhoosh.Activity) time.Time {
	if a.StartDatetime != "" {
		if t, err := time.Parse("2006-01-02T15:04:05.000Z", a.StartDatetime); err == nil {
			return t
		}
	}
	return time.Unix(a.DateUnix(), 0)
}

// SyncActivity downloads, fixes and uploads one activity and marks it as
// synced on success or duplicate. It does not check whether it was synced.
func SyncActivity(ctx context.Context, dl Downloader, up Uploader, store *Store, a mywhoosh.Activity) Outcome {
	raw, err := dl.Download(ctx, a)
	if err != nil {
		return Outcome{ResultError, fmt.Errorf("Download: %w", err)}
	}

	var fixed bytes.Buffer
	if _, err := fitfix.Fix(bytes.NewReader(raw), &fixed); err != nil {
		return Outcome{ResultError, fmt.Errorf("FIT-Korrektur: %w", err)}
	}

	result := ResultUploaded
	if err := up.Upload(ctx, fmt.Sprintf("mywhoosh_%s.fit", a.ID), fixed.Bytes()); err != nil {
		if !errors.Is(err, garmin.ErrDuplicate) {
			return Outcome{ResultError, fmt.Errorf("Upload: %w", err)}
		}
		result = ResultDuplicate
	}

	if err := store.MarkSynced(a.ID); err != nil {
		return Outcome{ResultError, fmt.Errorf("hochgeladen, aber Markierung nicht gespeichert: %w", err)}
	}
	return Outcome{Result: result}
}

// RunResult summarizes one sync run.
type RunResult struct {
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Uploaded   int       `json:"uploaded"`
	Duplicates int       `json:"duplicates"`
	Skipped    int       `json:"skipped"`
	Failed     int       `json:"failed"`
	Error      string    `json:"error,omitempty"` // run-level error
}

// Summary is a one-line description of the run for logs.
func (r RunResult) Summary() string {
	s := fmt.Sprintf("hochgeladen=%d duplikat=%d übersprungen=%d fehler=%d dauer=%s",
		r.Uploaded, r.Duplicates, r.Skipped, r.Failed, r.Finished.Sub(r.Started).Round(time.Millisecond))
	if r.Error != "" {
		s += " lauf-fehler=" + r.Error
	}
	return s
}

// Syncer runs complete sync passes.
type Syncer struct {
	Source  ActivitySource
	Dest    Destination
	Store   *Store
	History *History
	Days    int
	Logf    func(format string, args ...any)
	Now     func() time.Time // for tests; defaults to time.Now
}

func (s *Syncer) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Syncer) runError(r *RunResult, msg string) {
	r.Error = msg
	s.logf("Lauf abgebrochen: %s", msg)
	if err := s.History.Add(Entry{Time: s.now(), Result: ResultError, Message: msg}); err != nil {
		s.logf("Verlauf nicht gespeichert: %v", err)
	}
}

func serviceError(service string, err error) string {
	if errors.Is(err, ErrLoginRequired) {
		return service + ": " + ErrLoginRequired.Error()
	}
	return service + ": " + err.Error()
}

// RunOnce performs one sync pass over the activities of the last Days days.
func (s *Syncer) RunOnce(ctx context.Context) (r RunResult) {
	r.Started = s.now()
	defer func() {
		r.Finished = s.now()
		s.logf("Lauf beendet: %s", r.Summary())
	}()
	s.logf("Lauf gestartet (letzte %d Tage)", s.Days)

	if err := s.Source.Ready(ctx); err != nil {
		s.runError(&r, serviceError("MyWhoosh", err))
		return r
	}
	if err := s.Dest.Ready(ctx); err != nil {
		s.runError(&r, serviceError("Garmin", err))
		return r
	}

	acts, err := s.Source.Recent(ctx, s.Days)
	if err != nil {
		s.runError(&r, serviceError("MyWhoosh", fmt.Errorf("Aktivitäten laden: %w", err)))
		return r
	}

	cutoff := s.now().AddDate(0, 0, -s.Days)
	for _, a := range acts {
		if ctx.Err() != nil {
			s.runError(&r, "abgebrochen")
			return r
		}
		start := ActivityTime(a)
		if start.Before(cutoff) {
			continue
		}
		if s.Store.IsSynced(a.ID) {
			r.Skipped++
			continue
		}

		out := SyncActivity(ctx, s.Source, s.Dest, s.Store, a)
		e := Entry{Time: s.now(), ActivityID: a.ID, ActivityName: a.DisplayName(), ActivityDate: start, Result: out.Result}
		switch out.Result {
		case ResultUploaded:
			r.Uploaded++
			s.logf("✓ hochgeladen: %s (%s)", a.DisplayName(), start.Format(time.DateTime))
		case ResultDuplicate:
			r.Duplicates++
			s.logf("= bereits bei Garmin: %s (%s)", a.DisplayName(), start.Format(time.DateTime))
		default:
			r.Failed++
			e.Message = out.Err.Error()
			s.logf("✗ fehler: %s (%s): %v", a.DisplayName(), start.Format(time.DateTime), out.Err)
		}
		if err := s.History.Add(e); err != nil {
			s.logf("Verlauf nicht gespeichert: %v", err)
		}
	}
	return r
}
