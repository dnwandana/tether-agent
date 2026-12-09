package checkpoint

import (
	"encoding/json"
	"strings"
	"testing"
)

// BenchmarkTargetsLongCommand times the trigger for one long terminal command. The trigger
// reads the command one time, tests each parsed command, and finds the folders.
func BenchmarkTargetsLongCommand(b *testing.B) {
	cmd := "cd /p/app && " + strings.Repeat("go vet ./... && ", 400) + "bash -c 'rm -rf dist'"
	args, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := Targets("terminal", args, "/h", nil); len(got) != 1 || got[0] != "/p/app" {
			b.Fatalf("targets = %v", got)
		}
	}
}
