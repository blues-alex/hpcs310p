package hpcs310p

import (
	"fmt"

	"github.com/blues-alex/lms6000"
)

// ApplyCalibration applies a spectral profile and recomputes HPCS photon bands.
func ApplyCalibration(calibration *lms6000.Calibration, raw *MEASURE) (*MEASURE, error) {
	if err := calibration.CheckTarget("HPCS-310P"); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, fmt.Errorf("missing HPCS measurement")
	}
	corrected, err := calibration.Apply(&lms6000.Measure{Values: raw.Values, Spectrum: raw.Spectrum, ConditioningChannels: raw.ConditioningChannels})
	if err != nil {
		return nil, err
	}
	aliases := map[string]string{
		"x": "CIE x", "y": "CIE y", "u": "CIE u", "v": "CIE v",
		`u\"`: `CIE u\"`, `v\"`: `CIE v\"`, "HalfWidth": "Half width",
	}
	values := make(map[string]float64, len(MEASURE_KEYS))
	for _, key := range MEASURE_KEYS {
		source := key
		if alias, ok := aliases[key]; ok {
			source = alias
		}
		if value, ok := corrected.Values[source]; ok {
			values[key] = value
		}
	}
	for _, band := range []struct {
		key         string
		first, last int
	}{
		{"PPFD_UV", 350, 400},
		{"PPFD_B", 401, 500},
		{"PPFD_G", 501, 600},
		{"PPFD_R", 601, 700},
		{"PPFD_FR", 701, 780},
		{"PPFD_IR", 781, 800},
	} {
		flux, err := lms6000.PhotonFlux(corrected.Spectrum, band.first, band.last)
		if err != nil {
			return nil, fmt.Errorf("calibrated metric %q: %w", band.key, err)
		}
		values[band.key] = flux
	}
	values["PPFD"] = values["PPFD_B"] + values["PPFD_G"] + values["PPFD_R"]
	// Captured HPCS frames report planar irradiance in mW/cm², for both fields.
	values["Ee"] *= 0.1
	values["PAR"] = values["Ee"]
	return &MEASURE{Values: values, Spectrum: corrected.Spectrum, Calibrated: true, DeviceTime: raw.DeviceTime, ConditioningChannels: raw.ConditioningChannels}, nil
}
