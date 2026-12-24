// Package fixture has one wrong comparison.
package fixture

// Max returns the larger number.
func Max(a, b int) int {
	if a < b {
		return a
	}
	return b
}
