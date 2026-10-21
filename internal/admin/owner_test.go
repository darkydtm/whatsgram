package admin

import "testing"

// The driver is the identity allowed to pair the WhatsApp device. Deriving it from
// the smallest allowlisted ID means an accident of Telegram ID assignment decides
// who owns the account, so a configured owner must win over numeric ordering.
func TestConfiguredOwnerOutranksNumericOrdering(t *testing.T) {
	p, err := NewPolicyWithOwner(-100123, 42, []int64{42, 7, 9}, "BridgeBot")
	if err != nil {
		t.Fatal(err)
	}
	if p.DriverID() != 42 || !p.CanDriveAccount(42) {
		t.Fatalf("driver = %d, want the configured owner 42", p.DriverID())
	}
	if p.CanDriveAccount(7) || p.CanDriveAccount(9) {
		t.Fatal("only the owner may drive the account")
	}
}

// An owner outside the allowlist would hold rights no command path can reach, so the
// policy refuses to be built rather than silently granting a dead identity.
func TestOwnerMustBeAnOperator(t *testing.T) {
	if _, err := NewPolicyWithOwner(-100123, 5, []int64{42, 7}, "BridgeBot"); err == nil {
		t.Fatal("policy accepted an owner that is not allowlisted")
	}
	if _, err := NewPolicyWithOwner(-100123, -1, []int64{42}, "BridgeBot"); err == nil {
		t.Fatal("policy accepted a negative owner id")
	}
}

// Configs that predate the owner setting must keep working: zero means "derive it".
func TestZeroOwnerFallsBackToSmallestAllowedID(t *testing.T) {
	p, err := NewPolicyWithOwner(-100123, 0, []int64{42, 7}, "BridgeBot")
	if err != nil {
		t.Fatal(err)
	}
	if p.DriverID() != 7 {
		t.Fatalf("driver = %d, want the legacy fallback 7", p.DriverID())
	}
}
