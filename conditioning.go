package hpcs310p

import (
	"context"
	"errors"
	"time"
)

// Condition prepares exactly the next fresh exposure for a v3 or v4 profile. The
// caller owns the light: set every channel to 0.01, settle for at least 600 ms,
// and supply a callback confirming those levels before START and after readout.
// On success switch to the working levels, settle, and take the normal measurement.
// Keep exclusive control of the instrument and the light for the whole sequence.
func (l *HPCS310P) Condition(ctx context.Context, channels int, confirm func(context.Context) error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.conditioningChannels = 0
	if ctx == nil || channels < 2 || confirm == nil {
		return errors.New("invalid HPCS conditioning arguments")
	}
	_, mode, err := l.getTimeAverage()
	if err != nil {
		return err
	}
	if mode != 1 {
		return errors.New("HPCS conditioning requires automatic integration")
	}
	baseline, err := l.prepareBaseline(ctx)
	if err != nil {
		return err
	}
	if err = confirm(ctx); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = l.startFrom(baseline); err != nil {
		return err
	}
	frame, err := l.readStartedRaw(ctx)
	if err != nil {
		return err
	}
	adc, ms := frame.Values["Peak Signal"], frame.Values["Integral Time(ms)"]
	if adc <= 0 || adc >= 65535 || ms < 0 {
		return errors.New("invalid or saturated HPCS conditioning frame")
	}
	if ms == 0 {
		d, mode, err := l.getTimeAverage()
		if err != nil {
			return err
		}
		if mode != 1 || d <= 0 || d >= time.Millisecond {
			return errors.New("invalid HPCS conditioning integration")
		}
	}
	if err = confirm(ctx); err != nil {
		return err
	}
	l.conditioningStamp = frame.DeviceTime
	l.conditioningChannels = channels
	return nil
}
