package fixture

import "testing"

func TestMax(t *testing.T) {
	if got := Max(2, 7); got != 7 {
		t.Fatalf("Max(2, 7) = %d, want 7", got)
	}
}
