package sessions

import "testing"

// TestOpenTestDBSkipsFsync checks that the test DB helper gives the fast test DB, with
// synchronous OFF (0). Production keeps FULL (2).
func TestOpenTestDBSkipsFsync(t *testing.T) {
	var n int
	if err := openTestDB(t).QueryRow(`PRAGMA synchronous`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("PRAGMA synchronous = %d, want 0 (OFF): openTestDB must call dbtest.Open", n)
	}
}
