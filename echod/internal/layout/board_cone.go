//go:build dot && cone

package layout

const boardCone = "cone"

func buildBoard() (board, model, name string) {
	return boardCone, "Aether Cone", "Aether Cone"
}

func Cannoli() bool { return false }
func Brownie() bool { return false }
func Churro() bool  { return false }
func Lidar() bool   { return false }
