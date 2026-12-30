//go:build dot && cone

package speaker

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"syscall"

	"github.com/HuskerMinion/techo5/echod/internal/lib/alsa"
)

const (
	conePlayRate    = 44100 // IMX-TAS57XX runs natively at 44100 Hz on kernel 3.13.0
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

func openDevice(_ cardFormat) (playback, *alsa.Mixer, *os.File, bool, error) {
	m, err := alsa.OpenMixer(Card)
	if err != nil {
		return nil, nil, nil, false, fmt.Errorf("speaker: opening mixer: %w", err)
	}
	pb, err := alsa.OpenPlayback(Card, PlaybackDevice, conePlayConfig())
	if err != nil {
		_ = m.Close()
		return nil, nil, nil, false, fmt.Errorf("speaker: opening hw:%d,%d at %d Hz: %w", Card, PlaybackDevice, conePlayRate, err)
	}
	slog.Info("cone: playback open", "device", fmt.Sprintf("hw:%d,%d", Card, PlaybackDevice),
		"in_rate", Rate, "native_rate", conePlayRate, "period", conePlayPeriod, "periods", conePlayPeriods)
	return &conePlayback{
		pb:   pb,
		step: float64(Rate) / float64(conePlayRate),
	}, m, nil, false, nil
}

func reopenPlayback(_ *alsa.Mixer, _ cardFormat) (playback, error) {
	pb, err := alsa.OpenPlayback(Card, PlaybackDevice, conePlayConfig())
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
