// Package hpcs310p reads HPCS-310P spectra over a framed serial connection.
package hpcs310p

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"github.com/blues-alex/lms6000"
)

const (
	// Длина бинарного массива замера
	MEAS_LENGHT = 3000
	// DATA_OFS - смещение данных измерений в байтах
	DATA_OFS = 0x28
	// LENGHT_DATA - длина данных измерений в 32-битных словах
	LENGHT_DATA = 62
	// SPECTRUM_OFS - смещение спектральных данных в байтах
	SPECTRUM_OFS = 0x134
	// LENGHT_SPECTRUM - длина спектральных данных в 32-битных словах
	LENGHT_SPECTRUM = 451
	firstWavelength = 350
	timestampOffset = 0x120
	measureTimeout  = 30 * time.Second
	measurePoll     = 200 * time.Millisecond
)

var (
	ErrConnectionLost = errors.New("HPCS-310P: переподключите последовательный порт")
	// HALLO_MESS - команда приветствия устройства
	HALLO_MESS = []byte{0x8c, 0x00} //b'\x8c\x00'
	// START_MEASURE - команда начала измерения
	START_MEASURE = []byte{0x8c, 0x0e, 0x01} // b'\x8c\x0e\x01'
	// START_MULTI_MEASURES - команда начала множественного измерения
	START_MULTI_MEASURES = []byte{0x8c, 0x0e} // b'\x8c\x0e'
	// GET_DATA - команда получения данных
	GET_DATA = []byte{0x8c, 0x13} // b'\x8c\x13'
	// SET_TIME_AVERAVE - команда установки времени усреднения
	SET_TIME_AVERAVE = []byte{0x8c, 0x01} // b'\x8c\x01'
	// GET_TIME_AVERAVE - команда получения времени усреднения
	GET_TIME_AVERAVE = []byte{0x8c, 0x05} // b'\x8c\x05'

	// MEASURE_KEYS - список ключей измерений (62 элемента)
	MEASURE_KEYS = []string{
		"PAR", "PPFD", "PPFD_UV", "PPFD_B",
		"PPFD_G", "PPFD_R", "PPFD_FR", "PPFD_IR",
		"Kppfv", "Erb Ratio", "YPFD", "Chlorophyll A", "Chlorophyll B",
		"DLI", "CLI", "E(lx)", "Candle E(fc)", "CCT(K)", "Duv",
		"x", "y", "u", "v", `u\"`, `v\"`, "SDCM",
		"Ra", "R1", "R2", "R3", "R4", "R5", "R6", "R7", "R8", "R9", "R10", "R11", "R12", "R13", "R14", "R15",
		"Ee", "S/P", "Dominant", "Purity(%)", "HalfWidth", "Peak", "Center", "Centroid",
		"R ratio(%)", "G ratio(%)", "B ratio(%)", "Freq(Hz)",
		"FlickPercent", "FlickExponent", "DutyCycle", "FlickCycle(ms)",
		"Integral Time(ms)", "Peak Signal", "Dark Signal", "Compensate level",
	}
)

// MEASURE - структура для хранения данных измерений
type MEASURE struct {
	ConditioningChannels int `json:"-"`
	// Values - карта значений измерений с ключами из MEASURE_KEYS
	Values map[string]float64 `json:"-"`
	// Spectrum contains mW/(m²·nm) on the inclusive 350–800 nm grid.
	Spectrum   map[string]float64 `json:"spectrum"`
	Calibrated bool               `json:"-"`
	DeviceTime time.Time          `json:"-"`
}

// HPCS310P - структура для работы с устройством HPCS310P
type HPCS310P struct {
	// device - интерфейс для работы с серийным устройством
	mu          sync.Mutex
	device      SerialDevice
	calibration *lms6000.Calibration
	// TimeAverage - время усреднения измерений
	TimeAverage                           time.Duration
	pending                               *time.Time
	lastFrameAt                           time.Time
	connectionErr                         error
	conditioningStamp                     time.Time
	conditioningChannels, pendingChannels int
}

// SerialDevice - интерфейс для работы с серийным устройством
type SerialDevice interface {
	// Write - запись данных в устройство
	Write([]byte) (int, error)
	// Read - чтение данных из устройства
	Read([]byte) (int, error)
	// ReadMessage - чтение полного сообщения из устройства
	ReadMessage() ([]byte, error)
	// Close - закрытие соединения с устройством
	Close() error
}

// MarshalJSON - метод для сериализации MEASURE в JSON
func (m *MEASURE) MarshalJSON() ([]byte, error) {
	fields := make(map[string]any, len(MEASURE_KEYS)+1)
	for _, key := range MEASURE_KEYS {
		jsonKey := key
		// Preserve the JSON names emitted by the original encoder.
		switch key {
		case `u\"`:
			jsonKey = `u"`
		case `v\"`:
			jsonKey = `v"`
		}
		if val, ok := m.Values[key]; ok {
			fields[jsonKey] = val
		} else if m.Calibrated {
			fields[jsonKey] = nil
		}
	}
	if len(m.Spectrum) > 0 {
		fields["spectrum"] = m.Spectrum
	}
	return json.Marshal(fields)
}

// NewHPCS310P creates an instrument with an optional per-wavelength calibration file.
func NewHPCS310P(device SerialDevice, calibrationFile ...string) (*HPCS310P, error) {
	if device == nil {
		return nil, fmt.Errorf("HPCS310P serial device is nil")
	}
	if len(calibrationFile) > 1 {
		return nil, fmt.Errorf("expected at most one HPCS310P calibration file")
	}
	var calibration *lms6000.Calibration
	if len(calibrationFile) == 1 && calibrationFile[0] != "" {
		var err error
		calibration, err = lms6000.LoadCalibrationThrough(calibrationFile[0], firstWavelength+LENGHT_SPECTRUM-1)
		if err != nil {
			return nil, err
		}
		if err := calibration.CheckTarget("HPCS-310P"); err != nil {
			return nil, err
		}
	}
	lms := &HPCS310P{
		device:      device,
		calibration: calibration,
		TimeAverage: time.Second / 1000,
	}

	timeAverage, err := lms.GetTimeAverage()
	if err != nil {
		return nil, err
	}
	lms.TimeAverage = timeAverage

	return lms, nil
}

// GetTimeAverage - функция получения времени усреднения измерений
func (l *HPCS310P) GetTimeAverage() (time.Duration, error) {
	duration, _, err := l.GetIntegrationSettings()
	return duration, err
}

// GetIntegrationSettings reads the current time and mode without changing either.
// Mode 0 is fixed integration and mode 1 is automatic.
func (l *HPCS310P) GetIntegrationSettings() (time.Duration, byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.getTimeAverage()
}

func (l *HPCS310P) getTimeAverage() (time.Duration, byte, error) {
	ans, err := l.exchange(GET_TIME_AVERAVE)
	if err != nil {
		return 0, 0, err
	}

	if len(ans) != 7 {
		return 0, 0, l.failConnection(fmt.Errorf("unexpected HPCS310P integration time response (%d bytes)", len(ans)))
	}
	l.TimeAverage = time.Duration(binary.LittleEndian.Uint32(ans[2:6])) * time.Microsecond
	return l.TimeAverage, ans[6], nil
}

// SetTimeAverage - функция установки времени усреднения измерений
func (l *HPCS310P) SetTimeAverage(t time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t <= 0 || t%time.Microsecond != 0 || t.Microseconds() > math.MaxUint32 {
		return fmt.Errorf("integration time %s is outside the device range", t)
	}
	if l.pending != nil {
		return errors.New("HPCS-310P measurement is pending")
	}
	command := binary.LittleEndian.AppendUint32([]byte{0x8c, 0x01}, uint32(t.Microseconds()))
	l.conditioningChannels = 0
	ack, err := l.exchange(command)
	if err != nil {
		return err
	}
	if len(ack) != 2 {
		return l.failConnection(fmt.Errorf("unexpected SET_TIME_AVERAVE acknowledgement % x", ack))
	}
	actual, mode, err := l.getTimeAverage()
	if err != nil {
		return err
	}
	if actual != t {
		return fmt.Errorf("integration time verification failed: requested %s, device reports %s", t, actual)
	}
	if mode != 0 {
		return fmt.Errorf("HPCS-310P did not confirm fixed integration (mode %d)", mode)
	}
	return nil
}

// GetMEASURE - функция получения измерений
func (l *HPCS310P) GetMEASURE() (*MEASURE, error) {
	return l.GetMeasureContext(context.Background())
}

// GetMeasure is the idiomatic alias for GetMEASURE.
func (l *HPCS310P) GetMeasure() (*MEASURE, error) {
	return l.GetMEASURE()
}

// GetMeasureContext starts an exposure and waits for a newer device timestamp.
// Identical spectral values are valid. Keep exclusive control of the instrument.
func (l *HPCS310P) GetMeasureContext(ctx context.Context) (*MEASURE, error) {
	if ctx == nil {
		return nil, fmt.Errorf("measurement context is nil")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.getMeasure(ctx)
}

func (l *HPCS310P) getMeasure(ctx context.Context) (*MEASURE, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := l.startMeasure(); err != nil {
		return nil, fmt.Errorf("failed to start measurement: %w", err)
	}
	return l.readStartedMeasure(ctx)
}

// ReadStartedMeasure waits for and returns the measurement started by StartMEASURE.
func (l *HPCS310P) ReadStartedMeasure(ctx context.Context) (*MEASURE, error) {
	if ctx == nil {
		return nil, fmt.Errorf("measurement context is nil")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.readStartedMeasure(ctx)
}

// DiscardStartedMeasure waits for and discards a pending acquisition so its
// frame cannot be mistaken for the next requested measurement.
func (l *HPCS310P) DiscardStartedMeasure(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("measurement context is nil")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == nil {
		return nil
	}
	_, _, err := l.awaitFrame(ctx)
	return err
}

func (l *HPCS310P) readStartedMeasure(ctx context.Context) (*MEASURE, error) {
	measurement, err := l.readStartedRaw(ctx)
	if err != nil {
		return nil, err
	}
	if l.calibration != nil {
		return ApplyCalibration(l.calibration, measurement)
	}
	return measurement, nil
}

func (l *HPCS310P) readStartedRaw(ctx context.Context) (*MEASURE, error) {
	frame, stamp, err := l.awaitFrame(ctx)
	if err != nil {
		return nil, err
	}
	measurement, err := parseMEASURE(frame)
	if err != nil {
		return nil, err
	}
	measurement.DeviceTime = stamp
	measurement.ConditioningChannels = l.pendingChannels
	return measurement, nil
}

func (l *HPCS310P) awaitFrame(ctx context.Context) ([]byte, time.Time, error) {
	if l.pending == nil {
		return nil, time.Time{}, errors.New("no HPCS-310P measurement is pending")
	}
	ctx, cancel := context.WithTimeout(ctx, measureTimeout)
	defer cancel()
	for {
		timer := time.NewTimer(measurePoll)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
		if err := ctx.Err(); err != nil {
			return nil, time.Time{}, fmt.Errorf("HPCS-310P did not publish a newer frame (baseline %s): %w", *l.pending, err)
		}
		frame, stamp, err := l.readFrame()
		if err != nil {
			return nil, time.Time{}, err
		}
		if stamp.After(*l.pending) {
			l.pending = nil
			l.lastFrameAt = time.Now()
			return frame, stamp, ctx.Err()
		}
	}
}

func (l *HPCS310P) readFrame() ([]byte, time.Time, error) {
	m, err := l.exchange(GET_DATA)
	if err != nil {
		return nil, time.Time{}, err
	}
	if len(m) != MEAS_LENGHT || int(binary.BigEndian.Uint16(m[2:4])) != len(m)-4 {
		return nil, time.Time{}, l.failConnection(fmt.Errorf("invalid HPCS-310P frame length: %d bytes", len(m)))
	}
	field := m[timestampOffset : timestampOffset+20]
	var empty [20]byte
	if bytes.Equal(field, empty[:]) {
		return m, time.Time{}, nil // No result stored yet.
	}
	if field[10] != 0 || field[19] != 0 {
		return nil, time.Time{}, fmt.Errorf("invalid HPCS-310P timestamp %q", field)
	}
	stamp, err := time.Parse("2006-01-02 15:04:05", string(field[:10])+" "+string(field[11:19]))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("invalid HPCS-310P timestamp: %w", err)
	}
	return m, stamp, nil
}

func (l *HPCS310P) exchange(command []byte) ([]byte, error) {
	if l.connectionErr != nil {
		return nil, l.connectionErr
	}
	n, err := l.device.Write(command)
	if err == nil && n != len(command) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return nil, l.failConnection(fmt.Errorf("write command % x: %w", command[:2], err))
	}
	frame, err := l.device.ReadMessage()
	if err != nil {
		return nil, l.failConnection(fmt.Errorf("read reply to % x: %w", command[:2], err))
	}
	if !bytes.HasPrefix(frame, command[:2]) {
		return nil, l.failConnection(fmt.Errorf("unexpected reply to % x (%d bytes)", command[:2], len(frame)))
	}
	return frame, nil
}

func (l *HPCS310P) failConnection(err error) error {
	l.connectionErr = fmt.Errorf("%w: %w", ErrConnectionLost, err)
	l.pending = nil
	return l.connectionErr
}

// SwithToMultiMEASUREMod - функция переключения в режим множественных измерений
func (l *HPCS310P) SwithToMultiMEASUREMod() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending != nil {
		return errors.New("HPCS-310P measurement is pending")
	}
	l.conditioningChannels = 0
	_, err := l.exchange(START_MULTI_MEASURES)
	return err
}

// StartMEASURE - функция начала измерения
func (l *HPCS310P) StartMEASURE() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.startMeasure()
}

func (l *HPCS310P) startMeasure() error {
	baseline, err := l.prepareBaseline(context.Background())
	if err != nil {
		return err
	}
	return l.startFrom(baseline)
}

// PrepareMeasure reads the baseline ahead of a coordinated start. The returned
// function is single-use; keep exclusive control between preparation and start.
func (l *HPCS310P) PrepareMeasure(ctx context.Context) (func() error, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	baseline, err := l.prepareBaseline(ctx)
	if err != nil {
		return nil, err
	}
	used := false
	return func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		if used {
			return errors.New("prepared HPCS-310P start already used")
		}
		used = true
		if err := ctx.Err(); err != nil {
			return err
		}
		return l.startFrom(baseline)
	}, nil
}

func (l *HPCS310P) prepareBaseline(ctx context.Context) (time.Time, error) {
	if l.pending != nil {
		if _, _, err := l.awaitFrame(ctx); err != nil {
			return time.Time{}, fmt.Errorf("previous HPCS-310P measurement is still unconfirmed: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	_, baseline, err := l.readFrame()
	if err != nil {
		return time.Time{}, fmt.Errorf("read HPCS-310P measurement baseline: %w", err)
	}
	// Device timestamps have one-second resolution.
	if !baseline.IsZero() {
		last := l.lastFrameAt
		if last.IsZero() {
			last = time.Now()
		}
		timer := time.NewTimer(time.Until(last.Add(time.Second)))
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		}
	}
	return baseline, ctx.Err()
}

func (l *HPCS310P) startFrom(baseline time.Time) error {
	if l.pending != nil {
		return errors.New("HPCS-310P measurement is already pending")
	}
	l.pendingChannels = 0
	if baseline.Equal(l.conditioningStamp) {
		l.pendingChannels = l.conditioningChannels
	}
	l.conditioningChannels = 0
	response, err := l.exchange(START_MEASURE)
	if err != nil {
		return err
	}
	if len(response) != 2 {
		return l.failConnection(fmt.Errorf("unexpected START_MEASURE acknowledgement % x", response))
	}
	l.pending = &baseline
	return nil
}

// bytesToFloats - функция преобразования байтов в массив float32
func bytesToFloats(buf []byte) []float32 {
	if len(buf) == 0 {
		return nil
	}
	res := []float32{}

	for i := 0; i < len(buf); i += 4 {
		bt := buf[i : i+4]
		bits := binary.LittleEndian.Uint32(bt)
		float := math.Float32frombits(bits)
		res = append(res, float)
	}
	return res
}

// newMEASURE - функция создания нового экземпляра MEASURE
func newMEASURE() *MEASURE {
	m := MEASURE{}
	m.Values = map[string]float64{}
	m.Spectrum = map[string]float64{}
	return &m
}

// parseMEASURE - функция парсинга байтовых данных в структуру MEASURE
func parseMEASURE(m []byte) (*MEASURE, error) {
	if len(m) != MEAS_LENGHT {
		return nil, fmt.Errorf("invalid HPCS-310P measurement size %d", len(m))
	}
	data := bytesToFloats(m[DATA_OFS : DATA_OFS+(LENGHT_DATA*4)])
	spectrum := bytesToFloats(m[SPECTRUM_OFS : SPECTRUM_OFS+(LENGHT_SPECTRUM*4)])
	meas := newMEASURE()
	for n, v := range data {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Errorf("HPCS-310P non-finite measurement field %q", MEASURE_KEYS[n])
		}
		meas.Values[MEASURE_KEYS[n]] = float64(v)
	}
	for n, v := range spectrum {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Errorf("HPCS-310P non-finite spectrum at %d nm", n+firstWavelength)
		}
		meas.Spectrum[fmt.Sprintf("%d", n+firstWavelength)] = float64(v)
	}
	return meas, nil
}
