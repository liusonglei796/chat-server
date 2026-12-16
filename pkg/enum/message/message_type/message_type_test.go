package message_type

import "testing"

func TestMessageTypeValuesStable(t *testing.T) {
	if Text != 0 {
		t.Fatalf("Text = %d, want 0", Text)
	}
	if File != 2 {
		t.Fatalf("File = %d, want 2", File)
	}
	if Recall != 4 {
		t.Fatalf("Recall = %d, want 4", Recall)
	}
	if KickNotification != 99 {
		t.Fatalf("KickNotification = %d, want 99", KickNotification)
	}
}
