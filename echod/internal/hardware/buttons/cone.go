//go:build dot && cone

package buttons

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/godbus/dbus/v5"
)

const (
	coneDBusIface = "com.morseproject.tunehardwared"
	coneDBusPath  = dbus.ObjectPath("/com/morseproject/tunehardwared")
)

func init() {
	boardPoll = pollConeButtons
}

// pollConeButtons listens for Aether Cone hardware button and rotary encoder signals emitted by
// cone-mcud over the system D-Bus and translates them into TECHO5 button events.
// Accelerometer tap gestures (Tapped/DoubleTapped) are intentionally ignored to avoid false wakes.
func pollConeButtons(ctx context.Context, c *Controller) error {
	conn, err := dbus.SystemBus()
	if err != nil {
		return err
	}
	matchOpts := []dbus.MatchOption{
		dbus.WithMatchInterface(coneDBusIface),
		dbus.WithMatchObjectPath(coneDBusPath),
	}
	if err := conn.AddMatchSignal(matchOpts...); err != nil {
		return err
	}
	defer func() { _ = conn.RemoveMatchSignal(matchOpts...) }()

	ch := make(chan *dbus.Signal, 32)
	conn.Signal(ch)
	defer conn.RemoveSignal(ch)

	slog.Info("cone buttons: listening on D-Bus", "interface", coneDBusIface)
	for {
		select {
		case <-ctx.Done():
			return nil
		case sig, ok := <-ch:
			if !ok {
				return fmt.Errorf("cone buttons: D-Bus signal channel closed")
			}
			switch sig.Name {
			case coneDBusIface + ".Speech", coneDBusIface + ".PlayPause":
				c.emit(Action, Tap)
			case coneDBusIface + ".VolumeUp", coneDBusIface + ".EncoderClickedClockwise":
				c.emit(VolumeUp, Tap)
			case coneDBusIface + ".VolumeDown", coneDBusIface + ".EncoderClickedCounterClockwise":
				c.emit(VolumeDown, Tap)
			}
		}
	}
}
