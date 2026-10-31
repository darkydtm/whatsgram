package admin

import "testing"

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

func TestOwnerMustBeAnOperator(t *testing.T) {
	if _, err := NewPolicyWithOwner(-100123, 5, []int64{42, 7}, "BridgeBot"); err == nil {
		t.Fatal("policy accepted an owner that is not allowlisted")
	}
	if _, err := NewPolicyWithOwner(-100123, -1, []int64{42}, "BridgeBot"); err == nil {
		t.Fatal("policy accepted a negative owner id")
	}
}

func TestZeroOwnerFallsBackToSmallestAllowedID(t *testing.T) {
	p, err := NewPolicyWithOwner(-100123, 0, []int64{42, 7}, "BridgeBot")
	if err != nil {
		t.Fatal(err)
	}
	if p.DriverID() != 7 {
		t.Fatalf("driver = %d, want the legacy fallback 7", p.DriverID())
	}
}
