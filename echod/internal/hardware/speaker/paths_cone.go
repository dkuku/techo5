//go:build dot && cone

package speaker

import (
	"time"

	"github.com/HuskerMinion/techo5/echod/internal/config"
	"github.com/HuskerMinion/techo5/echod/internal/lib/asp"
)

type Output string

const (
	OutputSpeaker   Output = "speaker"
	OutputHeadphone Output = "headphone"
	OutputBoth      Output = "both"
)

func init() { hasJackDetect = false }

var (
	openSequence []kctl
	initSequence []kctl
	pathSequence = map[Output][]kctl{}
	headphoneOff []kctl
)

const gainOnPath = false

func withSpeakerGain(seq []kctl, _ Output, _ int) []kctl { return seq }
func speakerGainControls(int) []kctl                    { return nil }

const jackPoll = time.Second

func DetectOutput() Output { return OutputSpeaker }

const VolumeSteps = config.VolumeSteps

var volumeCurves = map[Output][VolumeSteps + 1]float64{
	OutputSpeaker:   coneCurve,
	OutputHeadphone: coneCurve,
	OutputBoth:      coneCurve,
}

var coneCurve = [VolumeSteps + 1]float64{
	-90, -54, -51, -48, -45, -42, -39, -36, -33, -30,
	-27.5, -25, -22.5, -20, -18, -16, -14, -12.5, -11, -9.5,
	-8.25, -7, -6, -5, -4.2, -3.5, -2.8, -2.1, -1.4, -0.7, 0,
}

const (
	period  = 1024
	periods = 6
)

const DRAMHold = ""
const startFull = false
const softRef = true
const MediaService = ""

const (
	AmpSwitch  = ""
	MuteSwitch = ""
)

var idleGate *ampGate

const mayHaveTAS5805M = false
const OutputBoost = 1.0
const DriverTuning = false

var tuningSet *asp.Set

var (
	firstCurves      = map[string][VolumeSteps + 1]float64{}
	builtinMusicRows = map[string][VolumeSteps + 1]int{}
)

const HasJack = false
const HasBoth = false

const (
	PlaybackDevice = 0
	hwRate         = Rate
	hwTrimDB       = 0.0
	hwBits         = Bits
)

func ownVolumeTable() bool { return false }
