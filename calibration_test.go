package hpcs310p

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/blues-alex/lms6000"
)

type calibrationTransport struct {
	t                 *testing.T
	frame             []byte
	writes            int
	badAck            bool
	command           byte
	starts, published int
	stale             bool
}

func (d *calibrationTransport) Write(command []byte) (int, error) {
	d.t.Helper()
	var expected []byte
	switch {
	case d.writes == 0:
		expected = GET_TIME_AVERAVE
	default:
		switch command[1] {
		case 0x13:
			expected = GET_DATA
		case 0x0e:
			expected = START_MEASURE
			if d.writes < 2 || d.command != 0x13 {
				d.t.Fatal("start without baseline")
			}
			d.starts++
			d.stale = true
		}
	}
	if !bytes.Equal(command, expected) {
		d.t.Fatalf("unexpected command %x", command)
	}
	d.writes++
	d.command = command[1]
	return len(command), nil
}

func (d *calibrationTransport) ReadMessage() ([]byte, error) {
	switch d.command {
	case 0x05:
		return []byte{0x8c, 0x05, 1, 0, 0, 0, 1}, nil
	case 0x0e:
		if d.badAck {
			return []byte{0x8c, 0x01}, nil
		}
		return []byte{0x8c, 0x0e}, nil
	default:
		frame := bytes.Clone(d.frame)
		if d.stale {
			d.stale = false
		} else {
			d.published = d.starts
		}
		if d.published > 0 {
			stamp := time.Date(2000, 1, 1, 0, 0, d.published, 0, time.UTC)
			copy(frame[timestampOffset:], stamp.Format("2006-01-02\x0015:04:05\x00"))
		}
		return frame, nil
	}
}

func (*calibrationTransport) Read([]byte) (int, error) { panic("unexpected read") }
func (*calibrationTransport) Close() error             { return nil }

func TestConstructorCalibration(t *testing.T) {
	gains := make(map[string]float64, LENGHT_SPECTRUM)
	for wavelength := 350; wavelength <= 800; wavelength++ {
		gains[strconv.Itoa(wavelength)] = 1
	}
	gains["555"] = 2
	profile := filepath.Join(t.TempDir(), "gains.json")
	data, err := json.Marshal(gains)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, data, 0600); err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, MEAS_LENGHT)
	frame[0], frame[1] = 0x8c, 0x13
	binary.BigEndian.PutUint16(frame[2:4], uint16(len(frame)-4))
	binary.LittleEndian.PutUint32(frame[DATA_OFS+15*4:], math.Float32bits(99)) // Device lux.
	binary.LittleEndian.PutUint32(frame[SPECTRUM_OFS+(555-350)*4:], math.Float32bits(1000))
	for _, path := range []string{"", profile} {
		transport := &calibrationTransport{t: t, frame: frame}
		device, err := NewHPCS310P(transport, path)
		if err != nil {
			t.Fatal(err)
		}
		measure, err := device.GetMEASURE()
		if err != nil {
			t.Fatal(err)
		}
		if path == "" {
			if measure.Calibrated || measure.Values["E(lx)"] != 99 || measure.Spectrum["555"] != 1000 {
				t.Fatal("raw measurement changed")
			}
			continue
		}
		if !measure.Calibrated || len(measure.Spectrum) != LENGHT_SPECTRUM || measure.Spectrum["555"] != 2000 || math.Abs(measure.Values["E(lx)"]-1366) > 1e-6 {
			t.Fatalf("unexpected calibrated 555 nm measurement: %v lx, spectrum point %v", measure.Values["E(lx)"], measure.Spectrum["555"])
		}
		if measure.Values["PPFD_G"] <= 0 || math.Abs(measure.Values["PPFD_G"]-measure.Values["PPFD"]) > 1e-9 {
			t.Fatal("photons were not assigned to the green band")
		}
		encoded, err := json.Marshal(measure)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil || len(fields) != 63 || string(fields["Freq(Hz)"]) != "null" || fields[`u"`] == nil {
			t.Fatalf("unexpected calibrated JSON (%d keys): %v", len(fields), err)
		}
	}
	transport := &calibrationTransport{t: t}
	if _, err := NewHPCS310P(transport, profile+".missing"); err == nil || transport.writes != 0 {
		t.Fatal("expected the invalid profile to fail before serial I/O")
	}
}

func TestGetMeasureAcceptsIdenticalConsecutiveFrames(t *testing.T) {
	frame := make([]byte, MEAS_LENGHT)
	frame[0], frame[1] = 0x8c, 0x13
	binary.BigEndian.PutUint16(frame[2:4], uint16(len(frame)-4))
	transport := &calibrationTransport{t: t, frame: frame}
	device, err := NewHPCS310P(transport)
	if err != nil {
		t.Fatal(err)
	}
	first, err := device.GetMeasure()
	if err != nil {
		t.Fatal(err)
	}
	second, err := device.GetMeasure()
	if err != nil {
		t.Fatalf("identical repeated measurements should be accepted: %v", err)
	}
	if len(first.Spectrum) != LENGHT_SPECTRUM || len(second.Spectrum) != LENGHT_SPECTRUM {
		t.Fatalf("unexpected spectrum lengths %d, %d", len(first.Spectrum), len(second.Spectrum))
	}
	if !second.DeviceTime.After(first.DeviceTime) || transport.published != 2 {
		t.Fatal("stale timestamp accepted")
	}
}

func TestGetMeasureRejectsInvalidStartAcknowledgement(t *testing.T) {
	frame := make([]byte, MEAS_LENGHT)
	frame[0], frame[1] = 0x8c, 0x13
	binary.BigEndian.PutUint16(frame[2:4], uint16(len(frame)-4))
	transport := &calibrationTransport{t: t, frame: frame, badAck: true}
	device, err := NewHPCS310P(transport)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := device.GetMeasure(); err == nil {
		t.Fatal("invalid START_MEASURE acknowledgement was accepted")
	}
}

func TestCanceledReadLeavesPending(t *testing.T) {
	frame := make([]byte, MEAS_LENGHT)
	copy(frame, GET_DATA)
	binary.BigEndian.PutUint16(frame[2:], uint16(len(frame)-4))
	transport := &calibrationTransport{t: t, frame: frame}
	device, err := NewHPCS310P(transport)
	if err != nil {
		t.Fatal(err)
	}
	if err := device.StartMEASURE(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := device.ReadStartedMeasure(ctx); !errors.Is(err, context.Canceled) || device.pending == nil {
		t.Fatalf("canceled read: %v, pending %v", err, device.pending)
	}
	if err := device.DiscardStartedMeasure(context.Background()); err != nil || device.pending != nil {
		t.Fatalf("discard: %v, pending %v", err, device.pending)
	}
}

func TestCapturedHPCSFrame(t *testing.T) {
	frame, err := os.ReadFile("testdata/hpcs310p-frame.bin")
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseMEASURE(frame)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Spectrum) != 451 || m.Values["Integral Time(ms)"] != 72 || m.Values["Peak Signal"] != 56383 || math.Abs(m.Values["PPFD"]-1.1629760265350342) > 1e-12 {
		t.Fatal("captured HPCS frame decoded incorrectly")
	}
	// Total PPFD covers only 401–700 nm; also pin the grid endpoints and the
	// UV peak to their wavelength labels in the captured frame.
	for nm, want := range map[string]float64{
		"350": 0.09884654730558395,
		"386": 111.06952667236328,
		"800": 0.6883048415184021,
	} {
		if got := m.Spectrum[nm]; got != want {
			t.Errorf("spectrum at %s nm = %g, want %g", nm, got, want)
		}
	}
	if got := math.Round(m.Values["Peak"]); got != 386 {
		t.Errorf("frame peak rounded to %g nm, want 386 nm", got)
	}
	flux, err := lms6000.PhotonFlux(m.Spectrum, 401, 700)
	if err != nil || math.Abs(flux-m.Values["PPFD"]) > 2e-6 {
		t.Fatalf("PPFD = %g, flux = %g, error = %v", m.Values["PPFD"], flux, err)
	}
	gains := make(map[string]float64, 451)
	for wavelength := 350; wavelength <= 800; wavelength++ {
		gains[strconv.Itoa(wavelength)] = 2
	}
	encoded, err := json.Marshal(gains)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := lms6000.ReadCalibrationThrough(bytes.NewReader(encoded), 800)
	if err != nil {
		t.Fatal(err)
	}
	corrected, err := ApplyCalibration(profile, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"PPFD", "PPFD_UV", "PPFD_B", "PPFD_G", "PPFD_R", "PPFD_FR", "PPFD_IR", "Ee", "PAR"} {
		if want := 2 * m.Values[key]; math.Abs(corrected.Values[key]-want) > 5e-6*want {
			t.Errorf("%s = %g, want %g", key, corrected.Values[key], want)
		}
	}
}
