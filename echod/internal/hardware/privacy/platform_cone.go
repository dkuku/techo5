//go:build dot && cone

package privacy

type noLED struct{}

func (noLED) SetBright(bool) error   { return nil }
func (noLED) Bright() (bool, error)  { return true, nil }

func platformMute() (Mute, error)  { return software{}, nil }
func platformLight() (LED, error)  { return noLED{}, nil }
func seedSoftwareCut(muted bool)   { softwareCut.Store(muted) }
