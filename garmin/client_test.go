package garmin

import (
	"errors"
	"testing"
)

func TestParseUploadResult(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr bool
		wantDup bool
	}{
		{"success", 201, `{"detailedImportResult":{"successes":[{"internalId":1}],"failures":[]}}`, false, false},
		{"accepted non-json", 202, ``, false, false},
		{"duplicate 409", 409, `{"detailedImportResult":{"failures":[{"messages":[{"code":202,"content":"Duplicate Activity."}]}]}}`, true, true},
		{"duplicate in failures", 200, `{"detailedImportResult":{"failures":[{"messages":[{"content":"Duplicate Activity."}]}]}}`, true, true},
		{"other failure", 200, `{"detailedImportResult":{"failures":[{"messages":[{"content":"Invalid file"}]}]}}`, true, false},
		{"server error", 500, `oops`, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := parseUploadResult(tt.status, []byte(tt.body))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if got := errors.Is(err, ErrDuplicate); got != tt.wantDup {
				t.Fatalf("errors.Is(err, ErrDuplicate) = %v, want %v (err=%v)", got, tt.wantDup, err)
			}
		})
	}
}
