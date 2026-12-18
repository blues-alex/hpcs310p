# HPCS-310P

[Русская документация](README.ru.md) · [Apache-2.0](LICENSE)

Go driver for the HPCS-310P spectrometer. Requires Go 1.25.1 or later. Spectral profiles and photon integrals use [lms6000](https://github.com/blues-alex/lms6000/tree/v0.1.0).

```sh
go get github.com/blues-alex/hpcs310p@v0.1.0
```

## Read a fresh frame without a profile

```go
import (
    "context"
    "github.com/blues-alex/hpcs310p"
)

func read(ctx context.Context, port hpcs310p.SerialDevice) (*hpcs310p.MEASURE, error) {
    meter, err := hpcs310p.NewHPCS310P(port)
    if err != nil { return nil, err }
    return meter.GetMeasureContext(ctx)
}
```

The caller opens and closes the serial port. Use one driver per instrument and keep it open for a series. `SerialDevice` requires `Read`, `Write`, `ReadMessage` and `Close`. Set finite I/O timeouts. `ReadMessage` must assemble one complete reply, including the command bytes, even across multiple reads. The tested transport uses 115200 baud, 8N1, at least 30 ms between writes and a 3 s deadline per reply.

`GetMeasureContext` starts a measurement and waits for a newer device timestamp. Avoid concurrent front-panel starts. On `ErrConnectionLost`, reopen the port and create a new driver. A 3000-byte frame contains 62 metrics and 451 samples. `Spectrum` maps `"350"` through `"800"` to mW/(m²·nm), step 1 nm.

## Calibration and photon flux

`NewHPCS310P(port, profilePath)` applies the profile to working frames. For v3/v4 profiles, repeat this sequence for **each** working exposure:

1. Use automatic integration. Set every light channel to 1% and wait at least 600 ms for settling.
2. Call `meter.Condition(ctx, channels, confirm)` with the profile's channel count. `confirm` checks the light settings before and after the conditioning exposure. It must not call back into the meter.
3. After success, set the working levels, allow the light to settle and call `meter.GetMeasureContext(ctx)`. Use only the working frame. Check `err` and `m.Calibrated` before using corrected data.

`Values["PPFD"]` covers **401–700 nm**, including after calibration. For **350–800 nm**, call `lms6000.PhotonFlux(m.Spectrum, 350, 800)` on the corrected frame. It returns µmol/(m²·s) and an error. Both endpoints are included. Apply a calibration only once.

Run `go test -race ./...` and `go vet ./...` without hardware. Tests use simulated replies and a captured frame in `testdata/`.
