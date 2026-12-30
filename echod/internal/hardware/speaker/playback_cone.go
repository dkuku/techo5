//go:build dot && cone

package speaker

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/HuskerMinion/techo5/echod/internal/lib/alsa"
)

const (
	conePlayRate    = 48000 // Exact 256fs (12.288 MHz MCLK) on Linux 7.4.0 PLL4_AUDIO=983.04 MHz
	conePlayPeriod  = 1024
	conePlayPeriods = 6
)

func conePlayConfig() alsa.Config {
	return alsa.Config{
		Channels:   Channels,
		Rate:       conePlayRate,
		Format:     alsa.FormatS16_LE,
		Bits:       16,
		PeriodSize: conePlayPeriod,
		Periods:    conePlayPeriods,
	}
}

func findConePlayCard() int {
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
			if strings.Contains(lower, "tas57xx") {
				return n
			}
		}
	}
	return Card
}

func openDevice(_ cardFormat) (playback, *alsa.Mixer, *os.File, bool, error) {
	card := findConePlayCard()
	m, err := alsa.OpenMixer(card)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("speaker: opening mixer card %d: %w", card, err)
	}
	pb, err := alsa.OpenPlayback(card, PlaybackDevice, conePlayConfig())
	if err != nil {
		_ = m.Close()
		return nil, nil, nil, false, fmt.Errorf("speaker: opening hw:%d,%d at %d Hz: %w", card, PlaybackDevice, conePlayRate, err)
	}
	slog.Info("cone: playback open", "device", fmt.Sprintf("hw:%d,%d", card, PlaybackDevice),
		"in_rate", Rate, "native_rate", conePlayRate, "period", conePlayPeriod, "periods", conePlayPeriods)
	return &conePlayback{
		pb:   pb,
		step: float64(Rate) / float64(conePlayRate),
	}, m, nil, false, nil
}

func reopenPlayback(_ *alsa.Mixer, _ cardFormat) (playback, error) {
	card := findConePlayCard()
	pb, err := alsa.OpenPlayback(card, PlaybackDevice, conePlayConfig())
	if err != nil {
		return nil, err
	}
	return &conePlayback{
		pb:   pb,
		step: float64(Rate) / float64(conePlayRate),
	}, nil
}

func volumeChanged(int)                {}
func (p *Player) followRing(bool, int) {}

// conePlayback wraps *alsa.Playback and linearly resamples 48000 Hz S16_LE stereo frames down to
// the Aether Cone TAS5731 driver's native 44100 Hz rate.
type conePlayback struct {
	pb       *alsa.Playback
	step     float64
	pos      float64
	prevL    int16
	prevR    int16
	hasPrev  bool
	outBuf   []byte
	pending  []byte
	inFrames [][2]int16
}

func (c *conePlayback) Write(p []byte) (int, error) {
	// Drain any unwritten tail from an earlier partial write / underrun retry first.
	if len(c.pending) > 0 {
		if err := c.writeAll(c.pending); err != nil {
			return 0, err
		}
		c.pending = nil
	}

	// Bit-exact passthrough when native hardware rate matches echod Rate (48000 Hz on Linux 7.4.0).
	if conePlayRate == Rate {
		if err := c.writeAll(p); err != nil {
			return 0, err
		}
		return len(p), nil
	}

	frames := len(p) / 4
	if frames <= 0 {
		return 0, nil
	}
	total := frames
	base := 0
	if c.hasPrev {
		total++
		base = 1
	}
	if cap(c.inFrames) < total {
		c.inFrames = make([][2]int16, total)
	} else {
		c.inFrames = c.inFrames[:total]
	}
	if c.hasPrev {
		c.inFrames[0][0] = c.prevL
		c.inFrames[0][1] = c.prevR
	}
	for i := range frames {
		off := i * 4
		c.inFrames[base+i][0] = int16(binary.LittleEndian.Uint16(p[off : off+2]))
		c.inFrames[base+i][1] = int16(binary.LittleEndian.Uint16(p[off+2 : off+4]))
	}

	// Compute resampler state in locals and only commit once the full output buffer is written.
	nextPos := c.pos
	c.outBuf = c.outBuf[:0]
	for int(nextPos)+1 < total {
		i := int(nextPos)
		frac := float32(nextPos - float64(i))
		l0, l1 := float32(c.inFrames[i][0]), float32(c.inFrames[i+1][0])
		r0, r1 := float32(c.inFrames[i][1]), float32(c.inFrames[i+1][1])
		l := int16(l0 + frac*(l1-l0))
		r := int16(r0 + frac*(r1-r0))
		c.outBuf = binary.LittleEndian.AppendUint16(c.outBuf, uint16(l))
		c.outBuf = binary.LittleEndian.AppendUint16(c.outBuf, uint16(r))
		nextPos += c.step
	}
	nextPos -= float64(total - 1)
	nextPrevL := c.inFrames[total-1][0]
	nextPrevR := c.inFrames[total-1][1]

	if len(c.outBuf) > 0 {
		if err := c.writeAll(c.outBuf); err != nil {
			return 0, err
		}
	}
	c.pos = nextPos
	c.prevL = nextPrevL
	c.prevR = nextPrevR
	c.hasPrev = true
	return len(p), nil
}

func (c *conePlayback) writeAll(b []byte) error {
	for len(b) > 0 {
		n, err := c.pb.Write(b)
		if n > 0 {
			b = b[n:]
		}
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if len(b) > 0 && len(b) < len(c.outBuf) {
				c.pending = b
			}
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (c *conePlayback) Close() error {
	return c.pb.Close()
}

func (c *conePlayback) Delay() (int, error) {
	d, err := c.pb.Delay()
	if err != nil {
		return 0, err
	}
	return int(int64(d) * Rate / conePlayRate), nil
}
