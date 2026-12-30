//go:build dot && cone

package led

import (
	"log/slog"
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	coneDBusDest  = "com.morseproject.tunehardwared"
	coneDBusPath  = dbus.ObjectPath("/com/morseproject/tunehardwared")
	coneDBusIface = "com.morseproject.tunehardwared"

	coneAnimIdle  uint32 = 1
	coneAnimPulse uint32 = 9
	coneAnimRing  uint32 = 16

	coneColorOff    uint32 = 0
	coneColorWhite  uint32 = 1
	coneColorOrange uint32 = 2
	coneColorGreen  uint32 = 3
	coneColorRed    uint32 = 4
	coneColorBlue   uint32 = 5
)

type coneRing struct {
	mu        sync.Mutex
	conn      *dbus.Conn
	lastAnim  uint32
	lastColor uint32
	hasLast   bool
}

func newConeRing() (*Ring, bool) {
	conn, err := dbus.SystemBus()
	if err != nil {
		slog.Warn("cone led: system dbus unavailable, ring disabled", "err", err)
		return &Ring{absent: true}, true
	}
	cr := &coneRing{conn: conn}
	return &Ring{cone: cr}, true
}

func (c *coneRing) setFrame(vals []byte) error {
	mixed := mixSegments(vals)
	anim, color := mapConeColor(int(mixed[0]), int(mixed[1]), int(mixed[2]))

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasLast && c.lastAnim == anim && c.lastColor == color {
		return nil
	}
	obj := c.conn.Object(coneDBusDest, coneDBusPath)
	if err := obj.Call(coneDBusIface+".StartLedAnimation", 0, anim, color).Err; err != nil {
		return err
	}
	c.lastAnim, c.lastColor, c.hasLast = anim, color, true
	return nil
}

func (c *coneRing) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hasLast = false
}

func (c *coneRing) setBootAnimation(on bool) error {
	if on {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	obj := c.conn.Object(coneDBusDest, coneDBusPath)
	if err := obj.Call(coneDBusIface+".StartLedAnimation", 0, coneAnimIdle, coneColorOff).Err; err != nil {
		return err
	}
	c.lastAnim, c.lastColor, c.hasLast = coneAnimIdle, coneColorOff, true
	return nil
}

// mapConeColor collapses 12 RGB segments (already mixed to peak RGB) into the Aether Cone MCU's
// documented palette (0=off, 1=white, 2=orange, 3=green, 4=red, 5=blue) using relative RGB ratios
// so dimmed white and dimmed orange keep their colors instead of collapsing to red.
func mapConeColor(r, g, b int) (uint32, uint32) {
	const threshold = 16
	peak := max(r, max(g, b))
	if peak < threshold {
		return coneAnimIdle, coneColorOff
	}
	// Neutral/white when all channels are close to the peak.
	if min(r, min(g, b))*100 >= peak*75 {
		return coneAnimRing, coneColorWhite
	}
	// Orange/amber: red dominant, meaningful green, low blue.
	if r == peak && g*100 >= r*35 && b*100 < r*45 {
		return coneAnimPulse, coneColorOrange
	}
	if r == peak {
		return coneAnimPulse, coneColorRed
	}
	if g == peak {
		return coneAnimRing, coneColorGreen
	}
	return coneAnimRing, coneColorBlue
}
