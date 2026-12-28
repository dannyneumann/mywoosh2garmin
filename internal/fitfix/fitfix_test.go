package fitfix

import (
	"bytes"
	"testing"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
)

// testFit builds a synthetic MyWhoosh-like FIT file: records with power,
// HR, cadence and temperature, and a session WITHOUT averages.
func testFit(t *testing.T) []byte {
	t.Helper()
	now := time.Now()
	activity := filedef.NewActivity()
	activity.FileId.
		SetType(typedef.FileActivity).
		SetTimeCreated(now).
		SetManufacturer(typedef.ManufacturerDevelopment).
		SetProduct(0)

	for i := 0; i < 10; i++ {
		activity.Records = append(activity.Records, mesgdef.NewRecord(nil).
			SetTimestamp(now.Add(time.Duration(i)*time.Second)).
			SetPower(200).
			SetHeartRate(150).
			SetCadence(90).
			SetTemperature(25))
	}
	activity.DeviceInfos = append(activity.DeviceInfos, mesgdef.NewDeviceInfo(nil).
		SetTimestamp(now).
		SetManufacturer(typedef.ManufacturerDevelopment))
	activity.Laps = append(activity.Laps, mesgdef.NewLap(nil).
		SetTimestamp(now.Add(10*time.Second)).
		SetStartTime(now))
	activity.Sessions = append(activity.Sessions, mesgdef.NewSession(nil).
		SetTimestamp(now.Add(10*time.Second)).
		SetStartTime(now).
		SetSport(typedef.SportCycling))
	activity.Activity = mesgdef.NewActivity(nil).
		SetTimestamp(now.Add(10 * time.Second)).
		SetType(typedef.ActivityManual).
		SetNumSessions(1)

	fit := activity.ToFIT(nil)
	var buf bytes.Buffer
	if err := encoder.New(&buf).Encode(&fit); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decodeActivity(t *testing.T, data []byte) *filedef.Activity {
	t.Helper()
	lis := filedef.NewListener()
	defer lis.Close()
	dec := decoder.New(bytes.NewReader(data), decoder.WithMesgListener(lis), decoder.WithBroadcastOnly())
	if _, err := dec.Decode(); err != nil {
		t.Fatalf("decode fixed file: %v", err)
	}
	a, ok := lis.File().(*filedef.Activity)
	if !ok {
		t.Fatalf("expected activity file, got %T", lis.File())
	}
	return a
}

func TestFix(t *testing.T) {
	var out bytes.Buffer
	st, err := Fix(bytes.NewReader(testFit(t)), &out)
	if err != nil {
		t.Fatalf("Fix: %v", err)
	}
	if st.Records != 10 || st.AvgPower != 200 || st.AvgHeartRate != 150 || st.AvgCadence != 90 {
		t.Errorf("unexpected stats: %+v", st)
	}

	result := decodeActivity(t, out.Bytes())

	t.Run("temperature stripped", func(t *testing.T) {
		for i, rec := range result.Records {
			if rec.Temperature != sint8Invalid {
				t.Errorf("record %d: temperature not removed (got %d)", i, rec.Temperature)
			}
		}
	})

	t.Run("session averages", func(t *testing.T) {
		if len(result.Sessions) == 0 {
			t.Fatal("no sessions in output")
		}
		s := result.Sessions[0]
		if s.AvgPower != 200 || s.AvgHeartRate != 150 || s.AvgCadence != 90 {
			t.Errorf("got power=%d hr=%d cad=%d, want 200/150/90", s.AvgPower, s.AvgHeartRate, s.AvgCadence)
		}
	})

	t.Run("device spoofed", func(t *testing.T) {
		if result.FileId.Manufacturer != garminManufacturer || result.FileId.Product != fenix6sProduct.Uint16() {
			t.Errorf("file_id not spoofed: manufacturer=%d product=%d", result.FileId.Manufacturer, result.FileId.Product)
		}
		if result.FileId.SerialNumber != fakeSerialNumber {
			t.Errorf("serial: got %d", result.FileId.SerialNumber)
		}
		for i, di := range result.DeviceInfos {
			if di.Manufacturer != garminManufacturer || di.Product != fenix6sProduct.Uint16() {
				t.Errorf("device_info %d not spoofed", i)
			}
		}
	})
}

func TestFixRejectsGarbage(t *testing.T) {
	if _, err := Fix(bytes.NewReader([]byte("not a fit file")), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for invalid input")
	}
}
