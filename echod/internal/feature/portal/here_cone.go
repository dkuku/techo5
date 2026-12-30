//go:build dot && cone

package portal

func here() bool                  { return false }
var hotspotHere = func() bool     { return false }
var speaksPassword = func() bool  { return true }
func deviceAP() apWay             { return apWay{iface: defaultAP} }
