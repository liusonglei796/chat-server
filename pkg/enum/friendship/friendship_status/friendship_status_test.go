package friendship_status

import "testing"

func TestFriendshipStatusDBValuesStable(t *testing.T) {
	// Persisted MySQL enum values; intentionally distinct from CheckFriendship gRPC wire contract
	// (0=non-friend, 1=normal, 2=I blocked peer, 3=peer blocked me, 4=unilaterally deleted).
	if NORMAL != 0 {
		t.Fatalf("NORMAL = %d, want 0 (persisted DB value; do not renumber to wire contract)", NORMAL)
	}
	if BLOCKED_BY != 1 {
		t.Fatalf("BLOCKED_BY = %d, want 1 (persisted DB value; do not renumber to wire contract)", BLOCKED_BY)
	}
	if BLOCKED != 2 {
		t.Fatalf("BLOCKED = %d, want 2 (persisted DB value; do not renumber to wire contract)", BLOCKED)
	}
}
