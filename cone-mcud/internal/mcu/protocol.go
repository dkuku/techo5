package mcu

import (
	"encoding/binary"
	"fmt"
	"os"
	"strings"
)

const (
	FrameHeader byte = 0x7E
	MinMsgType  byte = 0x30
	MaxMsgType  byte = 0x6B

	// Host -> MCU opcodes
	MsgPing                 byte = 0x30
	MsgPong                 byte = 0x31
	MsgGetSensorState       byte = 0x3D
	MsgStartLedAnimation    byte = 0x41
	MsgSetBootFlags         byte = 0x43
	MsgGetBootConfig        byte = 0x47
	MsgSetBootConfig        byte = 0x4E
	MsgResetLeds            byte = 0x4F
	MsgPowerOff             byte = 0x50
	MsgGetMCUVersion        byte = 0x51
	MsgEnterSleep           byte = 0x53
	MsgSetClock             byte = 0x54

	// MCU -> Host opcodes
	MsgButtonDown           byte = 0x34
	MsgButtonUp             byte = 0x35
	MsgEncoderCW            byte = 0x36
	MsgEncoderCCW           byte = 0x37
	MsgTapped               byte = 0x38
	MsgDoubleTapped         byte = 0x39
	MsgSensorState          byte = 0x3E
	MsgPowerOffRequest      byte = 0x45 // rear power switch: magic 0xDEADBEA7 + [timeoutSec, flags]
	MsgBootConfig           byte = 0x48
	MsgBatteryLevel         byte = 0x4A // seen live len=15 (010000...); not MCU_RESET
	MsgMCUReset             byte = 0x4D // per project_cone_mcud_plan.md
	MsgVersion              byte = 0x52

	// Magic prefix required for MCU -> Host 0x45 POWER_OFF (observed live: deadbea70f00).
	PowerMagic uint32 = 0xDEADBEA7

	// Button IDs
	ButtonVolumeUp   byte = 0
	ButtonVolumeDown byte = 1
	ButtonPlayPause  byte = 3

	// MaxFramePayload is the protocol maximum (1-byte length field).
	MaxFramePayload = 255
)

// Frame represents a decoded MCU protocol frame.
type Frame struct {
	Type    byte
	Payload []byte
}

// ButtonEvent describes a decoded button press or release.
type ButtonEvent struct {
	Down  bool
	ID    byte
	Flags byte
}

// EncoderEvent describes a decoded volume ring rotation event.
type EncoderEvent struct {
	Clockwise   bool
	Clicks      byte
	IsGrossTurn bool
}

// MCUVersion holds the firmware version reported by the Cypress PSoC MCU.
type MCUVersion struct {
	Major    byte
	Minor    byte
	Build    byte
	Revision byte
	Platform byte
}

// BootConfig holds the boot partition and flags reported by the MCU.
type BootConfig struct {
	BootType  uint32
	BootFlags uint32
}

// PowerEvent describes a validated MCU->host 0x45 POWER_OFF request.
type PowerEvent struct {
	TimeoutSec byte
	Flags      byte
}

// SensorState holds the parsed fields from a 0x3E SENSOR_STATE frame.
// All multi-byte fields are unsigned big-endian on the wire; signed fields
// (Temperature, Current) are converted after combining both unsigned bytes.
type SensorState struct {
	IsUnitPluggedIn        bool
	IsBatteryAvailable     bool
	IsBatteryCharging      bool
	Temperature            int32
	Voltage                uint32
	Current                int32
	CapacityRemaining      uint32
	FullChargeCapacity     uint32
	TimeToEmpty            uint32
	PercentCharge          uint32
	MagneticWakeup         bool
	AmbientLightLevelValid bool
	AmbientLightLevel      uint32
}

// BuildFrame encodes a host->MCU frame: 0x7E <type> <len> [payload...].
func BuildFrame(msgType byte, payload []byte) ([]byte, error) {
	if msgType < MinMsgType || msgType > MaxMsgType {
		return nil, fmt.Errorf("invalid msgType: 0x%02x (want 0x%02x..0x%02x)", msgType, MinMsgType, MaxMsgType)
	}
	if len(payload) > MaxFramePayload {
		return nil, fmt.Errorf("payload too large: %d > %d", len(payload), MaxFramePayload)
	}
	frame := make([]byte, 3+len(payload))
	frame[0] = FrameHeader
	frame[1] = msgType
	frame[2] = byte(len(payload))
	copy(frame[3:], payload)
	return frame, nil
}

// Parser incrementally extracts MCU->host frames from a byte stream.
type Parser struct {
	buf []byte
}

// Feed appends incoming bytes and returns all complete frames parsed so far.
func (p *Parser) Feed(data []byte) []Frame {
	if len(data) == 0 {
		return nil
	}
	p.buf = append(p.buf, data...)

	var frames []Frame
	i := 0
	for i < len(p.buf) {
		if p.buf[i] != FrameHeader {
			i++
			continue
		}
		if i+2 >= len(p.buf) {
			break // need header + type + len
		}
		msgType := p.buf[i+1]
		payloadLen := int(p.buf[i+2])
		if msgType < MinMsgType || msgType > MaxMsgType {
			i++
			continue
		}
		frameLen := 3 + payloadLen
		if i+frameLen > len(p.buf) {
			break // wait for full payload
		}
		var payload []byte
		if payloadLen > 0 {
			payload = make([]byte, payloadLen)
			copy(payload, p.buf[i+3:i+frameLen])
		}
		frames = append(frames, Frame{
			Type:    msgType,
			Payload: payload,
		})
		i += frameLen
	}

	if i > 0 {
		remaining := len(p.buf) - i
		if remaining > 0 {
			copy(p.buf, p.buf[i:])
			p.buf = p.buf[:remaining]
		} else {
			p.buf = p.buf[:0]
		}
	}

	return frames
}

// ParseButton decodes a 0x34 (down) or 0x35 (up) payload.
func ParseButton(msgType byte, payload []byte) (ButtonEvent, bool) {
	if (msgType != MsgButtonDown && msgType != MsgButtonUp) || len(payload) < 2 {
		return ButtonEvent{}, false
	}
	return ButtonEvent{
		Down:  msgType == MsgButtonDown,
		ID:    payload[0],
		Flags: payload[1],
	}, true
}

// ParseEncoder decodes a 0x36 (CW) or 0x37 (CCW) payload.
func ParseEncoder(msgType byte, payload []byte) (EncoderEvent, bool) {
	if (msgType != MsgEncoderCW && msgType != MsgEncoderCCW) || len(payload) < 3 {
		return EncoderEvent{}, false
	}
	clicks := payload[0]
	return EncoderEvent{
		Clockwise:   msgType == MsgEncoderCW,
		Clicks:      clicks,
		IsGrossTurn: clicks > 3,
	}, true
}

// ParseSensorState decodes a 0x3E payload (minimum 28 bytes).
func ParseSensorState(payload []byte) (SensorState, bool) {
	if len(payload) < 28 {
		return SensorState{}, false
	}
	return SensorState{
		IsUnitPluggedIn:        payload[0] != 0,
		IsBatteryAvailable:     payload[1] != 0,
		Voltage:                uint32(binary.BigEndian.Uint16(payload[4:6])),
		Current:                int32(int16(binary.BigEndian.Uint16(payload[6:8]))),
		IsBatteryCharging:      payload[8] != 0,
		Temperature:            int32(int16(binary.BigEndian.Uint16(payload[9:11]))),
		CapacityRemaining:      uint32(binary.BigEndian.Uint16(payload[11:13])),
		FullChargeCapacity:     uint32(binary.BigEndian.Uint16(payload[13:15])),
		TimeToEmpty:            uint32(binary.BigEndian.Uint16(payload[15:17])),
		PercentCharge:          uint32(payload[17]),
		MagneticWakeup:         payload[18] != 0,
		AmbientLightLevelValid: payload[19] != 0,
		AmbientLightLevel:      binary.BigEndian.Uint32(payload[20:24]),
	}, true
}

// ParseVersion decodes a 0x48 VERSION payload (minimum 5 bytes).
func ParseVersion(payload []byte) (MCUVersion, bool) {
	if len(payload) < 5 {
		return MCUVersion{}, false
	}
	return MCUVersion{
		Major:    payload[0],
		Minor:    payload[1],
		Build:    payload[2],
		Revision: payload[3],
		Platform: payload[4],
	}, true
}

// ParseBootConfig decodes a 0x48 BOOT_CONFIG payload.
// Live Cone MCU firmware 0.86.111.2 returns 2 bytes: [bootType, bootFlags]
// (e.g. 0x41 0x00 -> 'A', 0x00). Older docs assumed 8 bytes (2x BE uint32),
// which we still accept for compatibility.
func ParseBootConfig(payload []byte) (BootConfig, bool) {
	if len(payload) >= 8 {
		return BootConfig{
			BootType:  binary.BigEndian.Uint32(payload[0:4]),
			BootFlags: binary.BigEndian.Uint32(payload[4:8]),
		}, true
	}
	if len(payload) >= 2 {
		return BootConfig{
			BootType:  uint32(payload[0]),
			BootFlags: uint32(payload[1]),
		}, true
	}
	return BootConfig{}, false
}

// ParsePowerEvent validates the exact 6-byte MCU->host 0x45 POWER_OFF payload:
// 4-byte BE magic (0xDEADBEA7) + [timeoutSec, flags] (observed live: deadbea70f00).
func ParsePowerEvent(payload []byte) (PowerEvent, bool) {
	if len(payload) != 6 || binary.BigEndian.Uint32(payload[0:4]) != PowerMagic {
		return PowerEvent{}, false
	}
	return PowerEvent{
		TimeoutSec: payload[4],
		Flags:      payload[5],
	}, true
}

// ReadBootPartition reads an exact partition=<x> token from cmdlinePath
// and returns uppercase 'A', 'B', or 'F'.
func ReadBootPartition(cmdlinePath string) (byte, error) {
	data, err := os.ReadFile(cmdlinePath)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", cmdlinePath, err)
	}
	for _, field := range strings.Fields(string(data)) {
		if !strings.HasPrefix(field, "partition=") {
			continue
		}
		val := strings.TrimPrefix(field, "partition=")
		if len(val) != 1 {
			return 0, fmt.Errorf("invalid partition token %q", field)
		}
		p := val[0]
		if p >= 'a' && p <= 'z' {
			p -= 'a' - 'A'
		}
		if p == 'A' || p == 'B' || p == 'F' {
			return p, nil
		}
		return 0, fmt.Errorf("unknown boot partition %q", val)
	}
	return 0, fmt.Errorf("partition= not found in %s", cmdlinePath)
}
