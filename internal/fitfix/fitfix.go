// Package fitfix repairs MyWhoosh FIT activity files so Garmin Connect
// processes them fully (training effect, VO2max, training load).
package fitfix

import (
	"fmt"
	"io"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"
)

// FIT protocol invalid sentinel values per base type.
const (
	uint8Invalid  = uint8(0xFF)
	uint16Invalid = uint16(0xFFFF)
	sint8Invalid  = int8(0x7F)
)

// Device spoofing constants.
const (
	garminManufacturer = typedef.ManufacturerGarmin   // 1
	fenix6sProduct     = typedef.GarminProductFenix6s // 3288
	fakeSerialNumber   = uint32(3420897194)
)

// Stats describes what Fix found and changed.
type Stats struct {
	Records        int
	PowerSamples   int
	HRSamples      int
	CadenceSamples int
	AvgPower       uint16 // 0 if unchanged
	AvgHeartRate   uint8  // 0 if unchanged
	AvgCadence     uint8  // 0 if unchanged
}

// Fix reads a MyWhoosh FIT activity from in, fills missing session averages,
// strips temperature from records, spoofs the device identity to a Garmin
// Fenix 6S Pro and writes the result to out.
func Fix(in io.Reader, out io.Writer) (Stats, error) {
	var st Stats

	lis := filedef.NewListener()
	defer lis.Close()

	dec := decoder.New(in,
		decoder.WithMesgListener(lis),
		decoder.WithBroadcastOnly(),
	)
	if _, err := dec.Decode(); err != nil {
		return st, fmt.Errorf("decode: %w", err)
	}

	activity, ok := lis.File().(*filedef.Activity)
	if !ok {
		return st, fmt.Errorf("not an activity file (got %T)", lis.File())
	}

	var powers []uint16
	var heartRates, cadences []uint8
	for _, rec := range activity.Records {
		if rec.Power != uint16Invalid {
			powers = append(powers, rec.Power)
		}
		if rec.HeartRate != uint8Invalid {
			heartRates = append(heartRates, rec.HeartRate)
		}
		if rec.Cadence != uint8Invalid {
			cadences = append(cadences, rec.Cadence)
		}
		rec.Temperature = sint8Invalid
	}
	st.Records = len(activity.Records)
	st.PowerSamples, st.HRSamples, st.CadenceSamples = len(powers), len(heartRates), len(cadences)

	for _, sess := range activity.Sessions {
		if shouldFixU16(sess.AvgPower) && len(powers) > 0 {
			sess.AvgPower = avgU16(powers)
			st.AvgPower = sess.AvgPower
		}
		if shouldFixU8(sess.AvgHeartRate) && len(heartRates) > 0 {
			sess.AvgHeartRate = avgU8(heartRates)
			st.AvgHeartRate = sess.AvgHeartRate
		}
		if shouldFixU8(sess.AvgCadence) && len(cadences) > 0 {
			sess.AvgCadence = avgU8(cadences)
			st.AvgCadence = sess.AvgCadence
		}
	}

	spoofDevice(activity)

	fit := activity.ToFIT(nil)
	if err := encoder.New(out, encoder.WithProtocolVersion(proto.V2)).Encode(&fit); err != nil {
		return st, fmt.Errorf("encode: %w", err)
	}
	return st, nil
}

func shouldFixU16(v uint16) bool { return v == uint16Invalid || v == 0 }
func shouldFixU8(v uint8) bool   { return v == uint8Invalid || v == 0 }

func avgU16(vals []uint16) uint16 {
	var sum uint64
	for _, v := range vals {
		sum += uint64(v)
	}
	return uint16(sum / uint64(len(vals)))
}

func avgU8(vals []uint8) uint8 {
	var sum uint64
	for _, v := range vals {
		sum += uint64(v)
	}
	return uint8(sum / uint64(len(vals)))
}

func spoofDevice(activity *filedef.Activity) {
	activity.FileId.Manufacturer = garminManufacturer
	activity.FileId.Product = fenix6sProduct.Uint16()
	activity.FileId.SerialNumber = fakeSerialNumber

	for _, di := range activity.DeviceInfos {
		di.Manufacturer = garminManufacturer
		di.Product = fenix6sProduct.Uint16()
		di.SerialNumber = fakeSerialNumber
	}

}
