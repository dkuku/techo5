//go:build !(dot && cone)

package led

type coneRing struct{}

func newConeRing() (*Ring, bool)              { return nil, false }
func (*coneRing) setFrame([]byte) error       { return nil }
func (*coneRing) forget()                     {}
func (*coneRing) setBootAnimation(bool) error { return nil }
