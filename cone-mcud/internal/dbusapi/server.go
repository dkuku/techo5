package dbusapi

import (
	"encoding/binary"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/kuku/techo5-aether-cone/cone-mcud/internal/mcu"
)

const (
	BusName    = "com.morseproject.tunehardwared"
	ObjectPath = dbus.ObjectPath("/com/morseproject/tunehardwared")
	Interface  = "com.morseproject.tunehardwared"

	longPressThreshold = 1500 * time.Millisecond
	mcuReplyTimeout    = 2 * time.Second
	maxRawMessageLen   = 3 + mcu.MaxFramePayload
)

func invalidArgError(msg string) *dbus.Error {
	return &dbus.Error{
		Name: "com.morseproject.tunehardwared.Error.InvalidArgs",
		Body: []any{msg},
	}
}

// Custom D-Bus error name matching the original daemon.
func notImplementedError() *dbus.Error {
	return &dbus.Error{
		Name: "com.morseproject.tunehardwared.Error.NotImplemented",
		Body: []any{"Method not implemented"},
	}
}

func timeoutError(op string) *dbus.Error {
	return &dbus.Error{
		Name: "com.morseproject.tunehardwared.Error.Timeout",
		Body: []any{fmt.Sprintf("%s timed out waiting for MCU reply", op)},
	}
}

func ioError(err error) *dbus.Error {
	return &dbus.Error{
		Name: "com.morseproject.tunehardwared.Error.IO",
		Body: []any{err.Error()},
	}
}

// Sender abstracts UART writes for easy testing.
type Sender interface {
	SendFrame(msgType byte, payload []byte) error
	SendRaw(data []byte) error
}

// Server exposes com.morseproject.tunehardwared on the system D-Bus.
type Server struct {
	conn   *dbus.Conn
	sender Sender
	props  *prop.Properties
	debug  bool

	mu            sync.Mutex
	playPressed   bool
	playPressedAt time.Time
	pendingVer    []chan mcu.MCUVersion
	pendingBoot   []chan mcu.BootConfig
	pendingSensor []chan mcu.SensorState
	lastSensor    *mcu.SensorState
	asyncTx       func(msgType byte, payload []byte)
	onPowerOff    func(mcu.PowerEvent)
}

// SetPowerOffHandler registers a callback invoked asynchronously when the MCU
// sends a valid 0x45 POWER_OFF request (rear power switch).
func (s *Server) SetPowerOffHandler(fn func(mcu.PowerEvent)) {
	s.mu.Lock()
	s.onPowerOff = fn
	s.mu.Unlock()
}

// SetAsyncSender registers a non-blocking sender used from the UART reader
// goroutine (e.g. for PONG replies and post-reset LED clears).
func (s *Server) SetAsyncSender(fn func(msgType byte, payload []byte)) {
	s.mu.Lock()
	s.asyncTx = fn
	s.mu.Unlock()
}

func (s *Server) sendAsync(msgType byte, payload []byte) {
	s.mu.Lock()
	fn := s.asyncTx
	s.mu.Unlock()
	if fn != nil {
		fn(msgType, payload)
		return
	}
	if err := s.sender.SendFrame(msgType, payload); err != nil {
		log.Printf("async send 0x%02x failed: %v", msgType, err)
	}
}

// NewServer connects to the system D-Bus, exports the object and claims BusName.
func NewServer(sender Sender, debug bool) (*Server, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("connect system bus: %w", err)
	}

	s := &Server{
		conn:   conn,
		sender: sender,
		debug:  debug,
	}

	propsSpec := prop.Map{
		Interface: {
			"IsUnitPluggedIn":        {Value: false, Writable: false, Emit: prop.EmitFalse},
			"IsBatteryAvailable":     {Value: false, Writable: false, Emit: prop.EmitFalse},
			"IsBatteryCharging":      {Value: false, Writable: false, Emit: prop.EmitFalse},
			"Temperature":            {Value: int32(0), Writable: false, Emit: prop.EmitFalse},
			"Voltage":                {Value: uint32(0), Writable: false, Emit: prop.EmitFalse},
			"Current":                {Value: int32(0), Writable: false, Emit: prop.EmitFalse},
			"CapacityRemaining":      {Value: uint32(0), Writable: false, Emit: prop.EmitFalse},
			"FullChargeCapacity":     {Value: uint32(0), Writable: false, Emit: prop.EmitFalse},
			"TimeToEmpty":            {Value: uint32(0), Writable: false, Emit: prop.EmitFalse},
			"PercentCharge":          {Value: uint32(0), Writable: false, Emit: prop.EmitFalse},
			"MagneticWakeup":         {Value: false, Writable: false, Emit: prop.EmitFalse},
			"AmbientLightLevelValid": {Value: false, Writable: false, Emit: prop.EmitFalse},
			"AmbientLightLevel":      {Value: uint32(0), Writable: false, Emit: prop.EmitFalse},
		},
	}

	props, err := prop.Export(conn, ObjectPath, propsSpec)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("export properties: %w", err)
	}
	s.props = props

	if err := conn.Export(s, ObjectPath, Interface); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("export interface: %w", err)
	}

	if err := conn.Export(introspect.NewIntrospectable(introspectionNode()), ObjectPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("export introspect: %w", err)
	}

	reply, err := conn.RequestName(BusName, dbus.NameFlagReplaceExisting)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("request name %s: %w", BusName, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner && reply != dbus.RequestNameReplyAlreadyOwner {
		_ = conn.Close()
		return nil, fmt.Errorf("failed to acquire D-Bus name %s (reply=%d)", BusName, reply)
	}

	log.Printf("Acquired D-Bus name: %s", BusName)
	return s, nil
}

// Close releases the D-Bus connection.
func (s *Server) Close() error {
	return s.conn.Close()
}

// --- D-Bus methods ---

func (s *Server) ResetLeds() *dbus.Error {
	if err := s.sender.SendFrame(mcu.MsgResetLeds, nil); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) StartLedAnimation(animationType uint32, ledColor uint32) *dbus.Error {
	payload := []byte{byte(animationType), byte(ledColor), 0x00, 0x00}
	if err := s.sender.SendFrame(mcu.MsgStartLedAnimation, payload); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) StopLoopingLedAnimation() *dbus.Error {
	if err := s.sender.SendFrame(mcu.MsgResetLeds, nil); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) GetMCUVersion() (byte, byte, byte, byte, byte, *dbus.Error) {
	ch := make(chan mcu.MCUVersion, 1)
	s.mu.Lock()
	s.pendingVer = append(s.pendingVer, ch)
	s.mu.Unlock()

	if err := s.sender.SendFrame(mcu.MsgGetMCUVersion, nil); err != nil {
		s.removePendingVer(ch)
		return 0, 0, 0, 0, 0, ioError(err)
	}

	select {
	case v := <-ch:
		return v.Major, v.Minor, v.Build, v.Revision, v.Platform, nil
	case <-time.After(mcuReplyTimeout):
		s.removePendingVer(ch)
		return 0, 0, 0, 0, 0, timeoutError("GetMCUVersion")
	}
}

func (s *Server) SetBootConfig(bootType uint32, bootFlags uint32) *dbus.Error {
	if bootType != 'A' && bootType != 'B' && bootType != 'F' {
		return invalidArgError(fmt.Sprintf("invalid bootType 0x%x (want 'A', 'B', or 'F')", bootType))
	}
	if bootFlags > 0xFF {
		return invalidArgError(fmt.Sprintf("invalid bootFlags 0x%x (want 0x00..0xFF)", bootFlags))
	}
	payload := []byte{byte(bootType), byte(bootFlags)}
	log.Printf("SetBootConfig: type=%d ('%c') flags=0x%02x", bootType, byte(bootType), byte(bootFlags))
	if err := s.sender.SendFrame(mcu.MsgSetBootConfig, payload); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) SetBootFlags(bootFlags uint32) *dbus.Error {
	var payload [4]byte
	binary.BigEndian.PutUint32(payload[:], bootFlags)
	log.Printf("SetBootFlags: flags=0x%08x", bootFlags)
	if err := s.sender.SendFrame(mcu.MsgSetBootFlags, payload[:]); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) GetBootConfig() (uint32, uint32, *dbus.Error) {
	ch := make(chan mcu.BootConfig, 1)
	s.mu.Lock()
	s.pendingBoot = append(s.pendingBoot, ch)
	s.mu.Unlock()

	if err := s.sender.SendFrame(mcu.MsgGetBootConfig, nil); err != nil {
		s.removePendingBoot(ch)
		return 0, 0, ioError(err)
	}

	select {
	case bc := <-ch:
		return bc.BootType, bc.BootFlags, nil
	case <-time.After(mcuReplyTimeout):
		s.removePendingBoot(ch)
		return 0, 0, timeoutError("GetBootConfig")
	}
}

func (s *Server) SetClock(unixTime int32) *dbus.Error {
	var payload [4]byte
	binary.BigEndian.PutUint32(payload[:], uint32(unixTime))
	if err := s.sender.SendFrame(mcu.MsgSetClock, payload[:]); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) GetClock() (int32, *dbus.Error) {
	return 0, notImplementedError()
}

func (s *Server) RefreshSensorState() *dbus.Error {
	ch := make(chan mcu.SensorState, 1)
	s.mu.Lock()
	s.pendingSensor = append(s.pendingSensor, ch)
	s.mu.Unlock()

	if err := s.sender.SendFrame(mcu.MsgGetSensorState, nil); err != nil {
		s.removePendingSensor(ch)
		return ioError(err)
	}

	select {
	case <-ch:
		return nil
	case <-time.After(mcuReplyTimeout):
		s.removePendingSensor(ch)
		return timeoutError("RefreshSensorState")
	}
}

func (s *Server) SendRawMessage(message []byte) *dbus.Error {
	if len(message) == 0 {
		return nil
	}
	if len(message) > maxRawMessageLen {
		return invalidArgError(fmt.Sprintf("message too large: %d > %d", len(message), maxRawMessageLen))
	}
	if err := s.sender.SendRaw(message); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) PowerOff(shutdownTimer byte, restartDelay byte) *dbus.Error {
	payload := []byte{shutdownTimer, restartDelay}
	log.Printf("PowerOff: timer=%d restartDelay=%d", shutdownTimer, restartDelay)
	if err := s.sender.SendFrame(mcu.MsgPowerOff, payload); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) EnterSleep(sleepSeconds uint32) *dbus.Error {
	var payload [4]byte
	binary.BigEndian.PutUint32(payload[:], sleepSeconds)
	if err := s.sender.SendFrame(mcu.MsgEnterSleep, payload[:]); err != nil {
		return ioError(err)
	}
	return nil
}

func (s *Server) WriteI2cData(slaveAddress byte, registerAddress byte, payload []byte) (bool, *dbus.Error) {
	return false, notImplementedError()
}

func (s *Server) ReadI2cData(slaveAddress byte, registerAddress byte, numBytes byte) ([]byte, bool, *dbus.Error) {
	return nil, false, notImplementedError()
}

func (s *Server) SendNetworkStatus(status uint32) *dbus.Error {
	log.Printf("SendNetworkStatus: %d", status)
	return nil
}

func (s *Server) InvokeMcuCommand(command string) *dbus.Error {
	log.Printf("InvokeMcuCommand: %q (not implemented)", command)
	return notImplementedError()
}

// --- MCU frame handlers ---

// HandleFrame processes one decoded MCU->host frame.
func (s *Server) HandleFrame(f mcu.Frame) {
	if s.debug {
		log.Printf("MCU RX type=0x%02x len=%d payload=%x", f.Type, len(f.Payload), f.Payload)
	}

	switch f.Type {
	case mcu.MsgPing:
		if len(f.Payload) > 0 {
			seq := f.Payload[0]
			if s.debug {
				log.Printf("MCU PING seq=0x%02x, sending PONG", seq)
			}
			s.sendAsync(mcu.MsgPong, []byte{seq})
		}

	case mcu.MsgPong:
		if len(f.Payload) > 0 && s.debug {
			log.Printf("PONG seq=0x%02x", f.Payload[0])
		}

	case mcu.MsgButtonDown, mcu.MsgButtonUp:
		ev, ok := mcu.ParseButton(f.Type, f.Payload)
		if !ok {
			return
		}
		s.handleButton(ev)

	case mcu.MsgEncoderCW, mcu.MsgEncoderCCW:
		ev, ok := mcu.ParseEncoder(f.Type, f.Payload)
		if !ok {
			return
		}
		s.handleEncoder(ev)

	case mcu.MsgTapped:
		log.Printf("Accelerometer: single tap")
		s.emit("Tapped")

	case mcu.MsgDoubleTapped:
		log.Printf("Accelerometer: double tap")
		s.emit("DoubleTapped")

	case mcu.MsgSensorState:
		st, ok := mcu.ParseSensorState(f.Payload)
		if !ok {
			log.Printf("SENSOR_STATE short payload len=%d hex=%x", len(f.Payload), f.Payload)
			return
		}
		if s.debug {
			log.Printf("SENSOR_STATE raw=%x parsed=%+v", f.Payload, st)
		}
		s.handleSensorState(st)

	case mcu.MsgVersion:
		v, ok := mcu.ParseVersion(f.Payload)
		if !ok {
			log.Printf("VERSION short payload len=%d hex=%x", len(f.Payload), f.Payload)
			return
		}
		log.Printf("MCU version: %d.%d.%d.%d platform=%d", v.Major, v.Minor, v.Build, v.Revision, v.Platform)
		s.mu.Lock()
		waiters := s.pendingVer
		s.pendingVer = nil
		s.mu.Unlock()
		for _, ch := range waiters {
			ch <- v
		}

	case mcu.MsgPowerOffRequest:
		ev, ok := mcu.ParsePowerEvent(f.Payload)
		if !ok {
			log.Printf("Ignoring invalid MCU POWER_OFF (0x45) len=%d payload=%x", len(f.Payload), f.Payload)
			return
		}
		log.Printf("MCU POWER_OFF request: timeout=%ds flags=0x%02x", ev.TimeoutSec, ev.Flags)
		s.emit("PowerOffRequest", ev.TimeoutSec, ev.Flags)
		s.mu.Lock()
		fn := s.onPowerOff
		s.mu.Unlock()
		if fn != nil {
			go fn(ev)
		}

	case mcu.MsgBootConfig:
		bc, ok := mcu.ParseBootConfig(f.Payload)
		if !ok {
			log.Printf("BOOT_CONFIG short payload len=%d hex=%x", len(f.Payload), f.Payload)
			return
		}
		log.Printf("Boot config: type=%d flags=0x%08x", bc.BootType, bc.BootFlags)
		s.mu.Lock()
		waiters := s.pendingBoot
		s.pendingBoot = nil
		s.mu.Unlock()
		for _, ch := range waiters {
			ch <- bc
		}

	case mcu.MsgBatteryLevel:
		if s.debug {
			log.Printf("Battery/status update (0x4a) len=%d payload=%x", len(f.Payload), f.Payload)
		}

	case mcu.MsgMCUReset:
		log.Printf("MCU reset notification (0x%02x) len=%d payload=%x", f.Type, len(f.Payload), f.Payload)
		s.mu.Lock()
		s.playPressed = false
		s.mu.Unlock()
		s.sendAsync(mcu.MsgStartLedAnimation, []byte{0x01, 0x00, 0x00, 0x00})
		s.emit("MCUReset")

	default:
		log.Printf("Unknown MCU message type=0x%02x len=%d payload=%x", f.Type, len(f.Payload), f.Payload)
	}
}

func (s *Server) handleButton(ev mcu.ButtonEvent) {
	dir := "UP"
	if ev.Down {
		dir = "DOWN"
	}
	log.Printf("Button %s: id=%d flags=0x%02x", dir, ev.ID, ev.Flags)

	if ev.Down {
		if ev.ID == mcu.ButtonPlayPause {
			s.mu.Lock()
			s.playPressed = true
			s.playPressedAt = time.Now()
			s.mu.Unlock()
		}
		return
	}

	switch ev.ID {
	case mcu.ButtonVolumeUp:
		s.emit("VolumeUp")
	case mcu.ButtonVolumeDown:
		s.emit("VolumeDown")
	case mcu.ButtonPlayPause:
		s.mu.Lock()
		wasPressed := s.playPressed
		held := time.Since(s.playPressedAt)
		s.playPressed = false
		s.mu.Unlock()
		if !wasPressed {
			return
		}
		if held >= longPressThreshold {
			log.Printf("PlayPause long press (%dms) -> Speech", held.Milliseconds())
			s.emit("Speech")
		} else {
			s.emit("PlayPause")
		}
	}
}

func (s *Server) handleEncoder(ev mcu.EncoderEvent) {
	dir := "CCW"
	sig := "EncoderClickedCounterClockwise"
	if ev.Clockwise {
		dir = "CW"
		sig = "EncoderClickedClockwise"
	}
	log.Printf("Encoder %s: clicks=%d gross=%v", dir, ev.Clicks, ev.IsGrossTurn)
	s.emit(sig, ev.IsGrossTurn)
}

func (s *Server) handleSensorState(st mcu.SensorState) {
	s.mu.Lock()
	prev := s.lastSensor
	s.lastSensor = &st
	s.mu.Unlock()

	changed := make(map[string]dbus.Variant)
	update := func(name string, val any, diff bool) {
		v := dbus.MakeVariant(val)
		s.props.SetMust(Interface, name, val)
		if prev == nil || diff {
			changed[name] = v
		}
	}
	update("IsUnitPluggedIn", st.IsUnitPluggedIn, prev != nil && prev.IsUnitPluggedIn != st.IsUnitPluggedIn)
	update("IsBatteryAvailable", st.IsBatteryAvailable, prev != nil && prev.IsBatteryAvailable != st.IsBatteryAvailable)
	update("IsBatteryCharging", st.IsBatteryCharging, prev != nil && prev.IsBatteryCharging != st.IsBatteryCharging)
	update("Temperature", st.Temperature, prev != nil && prev.Temperature != st.Temperature)
	update("Voltage", st.Voltage, prev != nil && prev.Voltage != st.Voltage)
	update("Current", st.Current, prev != nil && prev.Current != st.Current)
	update("CapacityRemaining", st.CapacityRemaining, prev != nil && prev.CapacityRemaining != st.CapacityRemaining)
	update("FullChargeCapacity", st.FullChargeCapacity, prev != nil && prev.FullChargeCapacity != st.FullChargeCapacity)
	update("TimeToEmpty", st.TimeToEmpty, prev != nil && prev.TimeToEmpty != st.TimeToEmpty)
	update("PercentCharge", st.PercentCharge, prev != nil && prev.PercentCharge != st.PercentCharge)
	update("MagneticWakeup", st.MagneticWakeup, prev != nil && prev.MagneticWakeup != st.MagneticWakeup)
	update("AmbientLightLevelValid", st.AmbientLightLevelValid, prev != nil && prev.AmbientLightLevelValid != st.AmbientLightLevelValid)
	update("AmbientLightLevel", st.AmbientLightLevel, prev != nil && prev.AmbientLightLevel != st.AmbientLightLevel)

	if len(changed) > 0 {
		if err := s.conn.Emit(ObjectPath, "org.freedesktop.DBus.Properties.PropertiesChanged", Interface, changed, []string{}); err != nil && s.debug {
			log.Printf("emit PropertiesChanged failed: %v", err)
		}
	}

	s.mu.Lock()
	waiters := s.pendingSensor
	s.pendingSensor = nil
	s.mu.Unlock()
	for _, ch := range waiters {
		ch <- st
	}
}

func (s *Server) emit(signalName string, args ...any) {
	if err := s.conn.Emit(ObjectPath, Interface+"."+signalName, args...); err != nil {
		log.Printf("emit %s failed: %v", signalName, err)
	}
}

func (s *Server) removePendingVer(target chan mcu.MCUVersion) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, ch := range s.pendingVer {
		if ch == target {
			s.pendingVer = append(s.pendingVer[:i], s.pendingVer[i+1:]...)
			return
		}
	}
}

func (s *Server) removePendingBoot(target chan mcu.BootConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, ch := range s.pendingBoot {
		if ch == target {
			s.pendingBoot = append(s.pendingBoot[:i], s.pendingBoot[i+1:]...)
			return
		}
	}
}

func (s *Server) removePendingSensor(target chan mcu.SensorState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, ch := range s.pendingSensor {
		if ch == target {
			s.pendingSensor = append(s.pendingSensor[:i], s.pendingSensor[i+1:]...)
			return
		}
	}
}

func introspectionNode() *introspect.Node {
	return &introspect.Node{
		Interfaces: []introspect.Interface{
			introspect.IntrospectData,
			prop.IntrospectData,
			{
				Name: Interface,
				Methods: []introspect.Method{
					{Name: "ResetLeds"},
					{
						Name: "StartLedAnimation",
						Args: []introspect.Arg{
							{Name: "AnimationType", Type: "u", Direction: "in"},
							{Name: "LedColor", Type: "u", Direction: "in"},
						},
					},
					{Name: "StopLoopingLedAnimation"},
					{
						Name: "GetMCUVersion",
						Args: []introspect.Arg{
							{Name: "Major", Type: "y", Direction: "out"},
							{Name: "Minor", Type: "y", Direction: "out"},
							{Name: "Build", Type: "y", Direction: "out"},
							{Name: "Revision", Type: "y", Direction: "out"},
							{Name: "Platform", Type: "y", Direction: "out"},
						},
					},
					{
						Name: "SetBootConfig",
						Args: []introspect.Arg{
							{Name: "BootType", Type: "u", Direction: "in"},
							{Name: "BootFlags", Type: "u", Direction: "in"},
						},
					},
					{
						Name: "SetBootFlags",
						Args: []introspect.Arg{
							{Name: "BootFlags", Type: "u", Direction: "in"},
						},
					},
					{
						Name: "GetBootConfig",
						Args: []introspect.Arg{
							{Name: "BootType", Type: "u", Direction: "out"},
							{Name: "BootFlags", Type: "u", Direction: "out"},
						},
					},
					{
						Name: "SetClock",
						Args: []introspect.Arg{
							{Name: "time", Type: "i", Direction: "in"},
						},
					},
					{
						Name: "GetClock",
						Args: []introspect.Arg{
							{Name: "time", Type: "i", Direction: "out"},
						},
					},
					{Name: "RefreshSensorState"},
					{
						Name: "SendRawMessage",
						Args: []introspect.Arg{
							{Name: "Message", Type: "ay", Direction: "in"},
						},
					},
					{
						Name: "PowerOff",
						Args: []introspect.Arg{
							{Name: "ShutdownTimer", Type: "y", Direction: "in"},
							{Name: "RestartDelay", Type: "y", Direction: "in"},
						},
					},
					{
						Name: "EnterSleep",
						Args: []introspect.Arg{
							{Name: "SleepSeconds", Type: "u", Direction: "in"},
						},
					},
					{
						Name: "WriteI2cData",
						Args: []introspect.Arg{
							{Name: "SlaveAddress", Type: "y", Direction: "in"},
							{Name: "RegisterAddress", Type: "y", Direction: "in"},
							{Name: "Payload", Type: "ay", Direction: "in"},
							{Name: "Status", Type: "b", Direction: "out"},
						},
					},
					{
						Name: "ReadI2cData",
						Args: []introspect.Arg{
							{Name: "SlaveAddress", Type: "y", Direction: "in"},
							{Name: "RegisterAddress", Type: "y", Direction: "in"},
							{Name: "NumBytes", Type: "y", Direction: "in"},
							{Name: "Payload", Type: "ay", Direction: "out"},
							{Name: "Status", Type: "b", Direction: "out"},
						},
					},
					{
						Name: "SendNetworkStatus",
						Args: []introspect.Arg{
							{Name: "Status", Type: "u", Direction: "in"},
						},
					},
					{
						Name: "InvokeMcuCommand",
						Args: []introspect.Arg{
							{Name: "Command", Type: "s", Direction: "in"},
						},
					},
				},
				Signals: []introspect.Signal{
					{Name: "VolumeUp"},
					{Name: "VolumeDown"},
					{Name: "PlayPause"},
					{Name: "Pause"},
					{Name: "Speech"},
					{
						Name: "EncoderClickedClockwise",
						Args: []introspect.Arg{{Name: "IsGrossTurn", Type: "b"}},
					},
					{
						Name: "EncoderClickedCounterClockwise",
						Args: []introspect.Arg{{Name: "IsGrossTurn", Type: "b"}},
					},
					{Name: "Tapped"},
					{Name: "DoubleTapped"},
					{Name: "MCUReset"},
					{
						Name: "PowerOffRequest",
						Args: []introspect.Arg{
							{Name: "TimeoutSec", Type: "y"},
							{Name: "Flags", Type: "y"},
						},
					},
				},
				Properties: []introspect.Property{
					{Name: "IsUnitPluggedIn", Type: "b", Access: "read"},
					{Name: "IsBatteryAvailable", Type: "b", Access: "read"},
					{Name: "IsBatteryCharging", Type: "b", Access: "read"},
					{Name: "Temperature", Type: "i", Access: "read"},
					{Name: "Voltage", Type: "u", Access: "read"},
					{Name: "Current", Type: "i", Access: "read"},
					{Name: "CapacityRemaining", Type: "u", Access: "read"},
					{Name: "FullChargeCapacity", Type: "u", Access: "read"},
					{Name: "TimeToEmpty", Type: "u", Access: "read"},
					{Name: "PercentCharge", Type: "u", Access: "read"},
					{Name: "MagneticWakeup", Type: "b", Access: "read"},
					{Name: "AmbientLightLevelValid", Type: "b", Access: "read"},
					{Name: "AmbientLightLevel", Type: "u", Access: "read"},
				},
			},
		},
	}
}
