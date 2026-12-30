package mcu

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestLinuxTermiosSize(t *testing.T) {
	if got := unsafe.Sizeof(linuxTermios{}); got != 36 {
		t.Fatalf("sizeof(linuxTermios) = %d, want 36", got)
	}
}

func TestBuildFrame(t *testing.T) {
	f, err := BuildFrame(MsgStartLedAnimation, []byte{9, 5, 0, 0})
	if err != nil {
		t.Fatalf("BuildFrame error: %v", err)
	}
	want := []byte{0x7E, 0x41, 0x04, 0x09, 0x05, 0x00, 0x00}
	if !bytes.Equal(f, want) {
		t.Fatalf("got %x, want %x", f, want)
	}
}

func TestBuildFrameInvalid(t *testing.T) {
	if _, err := BuildFrame(0x01, nil); err == nil {
		t.Fatal("expected error for invalid msgType")
	}
	if _, err := BuildFrame(MsgPing, make([]byte, 256)); err == nil {
		t.Fatal("expected error for payload > 255 bytes")
	}
}

func TestParserFragmentedAndGarbage(t *testing.T) {
	var p Parser

	// Leading garbage + invalid type + split version frame + ping frame
	part1 := []byte{0x00, 0xFF, 0x7E, 0x01, 0x7E, MsgVersion, 0x05, 0x00, 0x56}
	if frames := p.Feed(part1); len(frames) != 0 {
		t.Fatalf("expected 0 frames from partial feed, got %d", len(frames))
	}

	part2 := []byte{0x6F, 0x02, 0x00, 0x7E, MsgPing, 0x01, 0x0A}
	frames := p.Feed(part2)
	if len(frames) != 2 {
		t.Fatalf("expected 2 frames, got %d", len(frames))
	}
	if frames[0].Type != MsgVersion {
		t.Fatalf("frame[0].Type = 0x%02x, want 0x%02x", frames[0].Type, MsgVersion)
	}
	v, ok := ParseVersion(frames[0].Payload)
	if !ok || v.Major != 0 || v.Minor != 86 || v.Build != 111 || v.Revision != 2 || v.Platform != 0 {
		t.Fatalf("unexpected version: %+v ok=%v", v, ok)
	}
	if frames[1].Type != MsgPing || len(frames[1].Payload) != 1 || frames[1].Payload[0] != 0x0A {
		t.Fatalf("unexpected ping frame: %+v", frames[1])
	}
}

func TestParserByteByByteAndZeroPayload(t *testing.T) {
	var p Parser
	raw := []byte{0x7E, MsgTapped, 0x00}
	var got []Frame
	for _, b := range raw {
		got = append(got, p.Feed([]byte{b})...)
	}
	if len(got) != 1 || got[0].Type != MsgTapped || len(got[0].Payload) != 0 {
		t.Fatalf("unexpected frames: %+v", got)
	}
}

func TestParseSensorStateUnsignedAndSigned(t *testing.T) {
	payload := make([]byte, 28)
	payload[0] = 1    // plugged in
	payload[1] = 1    // battery available
	payload[4] = 0x0F // voltage 0x0F9C = 3996 (tests high-bit byte 0x9C!)
	payload[5] = 0x9C
	payload[6] = 0xFF // current -250 (0xFF06)
	payload[7] = 0x06
	payload[8] = 1    // charging
	payload[9] = 0xFF // temp -10 (0xFFF6)
	payload[10] = 0xF6
	payload[17] = 85 // percent 85
	payload[19] = 1  // ALS valid
	payload[22] = 0x02
	payload[23] = 0x80 // ALS = 640

	st, ok := ParseSensorState(payload)
	if !ok {
		t.Fatal("ParseSensorState returned false")
	}
	if st.Voltage != 3996 {
		t.Fatalf("Voltage = %d, want 3996", st.Voltage)
	}
	if st.Current != -250 {
		t.Fatalf("Current = %d, want -250", st.Current)
	}
	if st.Temperature != -10 {
		t.Fatalf("Temperature = %d, want -10", st.Temperature)
	}
	if st.PercentCharge != 85 {
		t.Fatalf("PercentCharge = %d, want 85", st.PercentCharge)
	}
	if !st.AmbientLightLevelValid || st.AmbientLightLevel != 640 {
		t.Fatalf("ALS = (%v, %d), want (true, 640)", st.AmbientLightLevelValid, st.AmbientLightLevel)
	}
	if _, ok := ParseSensorState(payload[:27]); ok {
		t.Fatal("expected false for short sensor payload")
	}
}

func TestParseBootConfig(t *testing.T) {
	bc2, ok := ParseBootConfig([]byte{'A', 0x00})
	if !ok || bc2.BootType != 'A' || bc2.BootFlags != 0 {
		t.Fatalf("unexpected 2-byte boot config: %+v ok=%v", bc2, ok)
	}
	payload := []byte{0, 0, 0, 'A', 0, 0, 0, 0x01}
	bc, ok := ParseBootConfig(payload)
	if !ok || bc.BootType != 'A' || bc.BootFlags != 1 {
		t.Fatalf("unexpected 8-byte boot config: %+v ok=%v", bc, ok)
	}
	if _, ok := ParseBootConfig(payload[:1]); ok {
		t.Fatal("expected false for short boot config payload")
	}
}

func TestParseButtonAndEncoder(t *testing.T) {
	ev, ok := ParseButton(MsgButtonDown, []byte{ButtonPlayPause, 0x00})
	if !ok || !ev.Down || ev.ID != ButtonPlayPause {
		t.Fatalf("unexpected button event: %+v ok=%v", ev, ok)
	}
	if _, ok := ParseButton(MsgEncoderCW, []byte{0, 0}); ok {
		t.Fatal("expected false for non-button msgType")
	}
	enc3, ok := ParseEncoder(MsgEncoderCW, []byte{3, 0, 0})
	if !ok || !enc3.Clockwise || enc3.Clicks != 3 || enc3.IsGrossTurn {
		t.Fatalf("unexpected encoder boundary event: %+v ok=%v", enc3, ok)
	}
	enc4, ok := ParseEncoder(MsgEncoderCCW, []byte{4, 0, 0})
	if !ok || enc4.Clockwise || enc4.Clicks != 4 || !enc4.IsGrossTurn {
		t.Fatalf("unexpected encoder event: %+v ok=%v", enc4, ok)
	}
}

func TestParsePowerEvent(t *testing.T) {
	ev, ok := ParsePowerEvent([]byte{0xDE, 0xAD, 0xBE, 0xA7, 0x0F, 0x00})
	if !ok || ev.TimeoutSec != 15 || ev.Flags != 0 {
		t.Fatalf("unexpected power event: %+v ok=%v", ev, ok)
	}
	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{"bad_magic", []byte{0xDE, 0xAD, 0xBE, 0xA6, 0x0F, 0x00}},
		{"too_short_3", []byte{0xDE, 0xAD, 0xBE}},
		{"too_short_4", []byte{0xDE, 0xAD, 0xBE, 0xA7}},
		{"too_short_5", []byte{0xDE, 0xAD, 0xBE, 0xA7, 0x0F}},
		{"too_long_7", []byte{0xDE, 0xAD, 0xBE, 0xA7, 0x0F, 0x00, 0x01}},
	} {
		if _, ok := ParsePowerEvent(tc.payload); ok {
			t.Fatalf("%s: expected false", tc.name)
		}
	}

	var p Parser
	frames := p.Feed([]byte{0xFF, 0x7E, MsgPowerOffRequest, 0x06, 0xDE, 0xAD, 0xBE, 0xA7, 0x0F, 0x00})
	if len(frames) != 1 || frames[0].Type != MsgPowerOffRequest {
		t.Fatalf("unexpected frames: %+v", frames)
	}
	if ev, ok := ParsePowerEvent(frames[0].Payload); !ok || ev.TimeoutSec != 15 || ev.Flags != 0 {
		t.Fatalf("unexpected parsed power frame: %+v ok=%v", ev, ok)
	}
}

func TestReadBootPartition(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		content string
		want    byte
		wantErr bool
	}{
		{"exact_a", "console=ttymxc1,115200 root=/dev/mmcblk0p2 partition=a bootflag=0x00", 'A', false},
		{"ignore_prefix", "prev_partition=b partition=a bootflag=0x00", 'A', false},
		{"missing", "console=ttymxc1,115200 root=/dev/mmcblk0p2", 0, true},
		{"bad_len", "partition=ab", 0, true},
		{"unknown", "partition=x", 0, true},
	}
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name)
		if err := os.WriteFile(p, []byte(tc.content), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := ReadBootPartition(p)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, wantErr = %v", tc.name, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
