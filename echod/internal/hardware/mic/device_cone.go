//go:build dot && cone

package mic

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/lib/alsa"
	"github.com/HuskerMinion/techo5/echod/internal/lib/echoref"
)

const (
	Channels      = 4
	CaptureDevice = 0

	Mics     = 2
	RefFirst = 2
	Refs     = 2

	maxMics = 2

	CenterMic = 0

	CancelOnMix = true

	coneMicCard     = 1
	coneMicDevice   = 0
	coneMicChannels = 2
	coneMicRate     = 48000 // Exact 256fs (12.288 MHz MCLK) on Linux 7.4.0; clean 3:1 ratio to 16 kHz
	coneMicPeriod   = 1024
	coneMicPeriods  = 8

	MediaService     = ""
	VendorBeamformer = false
)

const vendorBeamformerSkipped = false

var adcs []string

func boardReferenceFollows() bool { return false }

func setBoardGain(_ *alsa.Mixer, db int) bool {
	slog.Info("cone: software microphone gain ignored (hardware PGA untouched)", "db", db)
	return true
}

func resetsOnMute() bool { return false }

func findConeMicCard() int {
	data, err := os.ReadFile("/proc/asound/cards")
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			n, err := strconv.Atoi(fields[0])
			if err != nil {
				continue
			}
			lower := strings.ToLower(line)
			if strings.Contains(lower, "conemic") || strings.Contains(lower, "cone-mic") || strings.Contains(lower, "cs53l30") {
				return n
			}
		}
	}
	return coneMicCard
}

func openDevice() (capture, error) {
	echoref.Use(true)
	echoref.Rejoin()

	card := findConeMicCard()
	pcm, err := alsa.OpenPrepared(card, coneMicDevice, alsa.Config{
		Channels:   coneMicChannels,
		Rate:       coneMicRate,
		Format:     alsa.FormatS16_LE,
		Bits:       16,
		PeriodSize: coneMicPeriod,
		Periods:    coneMicPeriods,
	})
	if err != nil {
		return nil, fmt.Errorf("cone mic hw:%d,%d: %w", card, coneMicDevice, err)
	}
	if err := pcm.Start(); err != nil {
		_ = pcm.Close()
		return nil, fmt.Errorf("cone mic start: %w", err)
	}
	slog.Info("cone: capture open", "mics", fmt.Sprintf("hw:%d,%d", card, coneMicDevice),
		"native_rate", coneMicRate, "out_rate", Rate, "channels", coneMicChannels)
	return &coneCapture{
		pcm:   pcm,
		raw:   make([]byte, coneMicPeriod*coneMicChannels*2),
		clock: echoref.NewClock(Rate),
		step:  float64(coneMicRate) / float64(Rate),
	}, nil
}

// coneCapture reads 44100 Hz S16_LE stereo frames from CS53L30, resamples them to 16000 Hz
// using linear interpolation, fills stereo software echo reference from lib/echoref, and emits
// 4-channel S24_3LE frames [mic0, mic1, ref0, ref1].
type coneCapture struct {
	pcm   *alsa.Capture
	raw   []byte
	inL   []float32
	inR   []float32
	softL []float32
	softR []float32
	refL  []float32
	refR  []float32
	pos   float64
	step  float64
	got   uint64
	clock echoref.Clock
}

func (c *coneCapture) Read(buf []byte) (int, error) {
	const frameBytes = Channels * (Bits / 8) // 4 * 3 = 12 bytes
	maxOut := len(buf) / frameBytes
	if maxOut <= 0 {
		return 0, nil
	}
	if cap(c.softL) < maxOut {
		c.softL = make([]float32, maxOut)
		c.softR = make([]float32, maxOut)
	}
	if cap(c.refL) < maxOut {
		c.refL = make([]float32, maxOut)
		c.refR = make([]float32, maxOut)
	}
	c.softL, c.softR = c.softL[:maxOut], c.softR[:maxOut]

	out := 0
	for out < maxOut {
		if int(c.pos)+1 >= len(c.inL) {
			if err := c.refill(); err != nil {
				if errors.Is(err, alsa.ErrOverrun) {
					c.reset()
				}
				return 0, err
			}
		}
		i := int(c.pos)
		frac := float32(c.pos - float64(i))
		c.softL[out] = c.inL[i] + frac*(c.inL[i+1]-c.inL[i])
		c.softR[out] = c.inR[i] + frac*(c.inR[i+1]-c.inR[i])
		c.pos += c.step
		out++
	}

	refL, refR := c.refL[:out], c.refR[:out]
	clear(refL)
	clear(refR)
	if d, err := c.pcm.Delay(); err == nil && d >= 0 {
		// Account for unemitted samples still buffered in c.inL so echoref timing tracks
		// the last emitted 16 kHz frame rather than the newest 44.1 kHz PCM frame.
		tail := 0.0
		if len(c.inL) > 0 {
			if t := float64(len(c.inL)-1) - (c.pos - c.step); t > 0 {
				tail = t
			}
		}
		last := time.Now().Add(-time.Duration((float64(d)+tail)*float64(time.Second)/coneMicRate))
		c.clock.Mark(c.got+uint64(out)-1, last)
		echoref.Fill(refL, refR, c.clock.At(c.got))
	} else {
		echoref.Rejoin()
	}
	c.got += uint64(out)

	for i := range out {
		off := i * frameBytes
		putS24LE(buf[off:off+3], c.softL[i])
		putS24LE(buf[off+3:off+6], c.softR[i])
		putS24LE(buf[off+6:off+9], refL[i])
		putS24LE(buf[off+9:off+12], refR[i])
	}
	return out * frameBytes, nil
}

func (c *coneCapture) reset() {
	c.inL = c.inL[:0]
	c.inR = c.inR[:0]
	c.pos = 0
	c.clock.Reset()
	echoref.Rejoin()
}

func (c *coneCapture) refill() error {
	// Read first so errors (e.g. ErrOverrun) never corrupt c.pos or carry state.
	n, err := c.pcm.Read(c.raw)
	if err != nil {
		return err
	}
	frames := n / (coneMicChannels * 2)
	if frames <= 0 {
		return fmt.Errorf("cone mic: empty read")
	}

	var carryL, carryR float32
	hasCarry := len(c.inL) > 0
	if hasCarry {
		carryL = c.inL[len(c.inL)-1]
		carryR = c.inR[len(c.inR)-1]
		c.pos -= float64(len(c.inL) - 1)
		if c.pos < 0 {
			c.pos = 0
		}
	} else {
		c.pos = 0
	}

	base := 0
	total := frames
	if hasCarry {
		total++
		base = 1
	}
	if cap(c.inL) < total {
		c.inL = make([]float32, total)
		c.inR = make([]float32, total)
	} else {
		c.inL = c.inL[:total]
		c.inR = c.inR[:total]
	}
	if hasCarry {
		c.inL[0] = carryL
		c.inR[0] = carryR
	}
	const scale = 1.0 / 32768.0
	for i := range frames {
		off := i * 4
		c.inL[base+i] = float32(int16(binary.LittleEndian.Uint16(c.raw[off:off+2]))) * scale
		c.inR[base+i] = float32(int16(binary.LittleEndian.Uint16(c.raw[off+2:off+4]))) * scale
	}
	return nil
}

func (c *coneCapture) Close() error {
	echoref.Use(false)
	return c.pcm.Close()
}

func putS24LE(dst []byte, v float32) {
	if v > 1 {
		v = 1
	} else if v < -1 {
		v = -1
	}
	s := int32(v * 8388607.0)
	dst[0] = byte(s)
	dst[1] = byte(s >> 8)
	dst[2] = byte(s >> 16)
}
