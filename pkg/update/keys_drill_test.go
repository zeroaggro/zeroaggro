//go:build zeroaggro_drill

package update

import "testing"

// In a drill build the drill slot follows the keys.go slots. Without -X
// drillKey it is empty and skipped, so the build trusts no extra key.
func TestDrillBuildAddsOnlyTheDrillSlot(t *testing.T) {
	if len(trustedKeySlots) != 3 || trustedKeySlots[2].name != drillMarker || trustedKeySlots[2].b64 != drillKey {
		t.Fatalf("trustedKeySlots = %v", trustedKeySlots)
	}
}
