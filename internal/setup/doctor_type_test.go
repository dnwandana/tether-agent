package setup

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dnwandana/tether-agent/internal/dashboard"
	"github.com/dnwandana/tether-agent/internal/gateway"
)

// TestDoctorTypeIsShared checks that the three doctor names are one type, with the field
// order and the JSON tags of the dashboard.
func TestDoctorTypeIsShared(t *testing.T) {
	want := reflect.TypeFor[gateway.DoctorCheck]()
	if got := reflect.TypeFor[Check](); got != want {
		t.Fatalf("setup.Check is %v, want %v", got, want)
	}
	if got := reflect.TypeFor[dashboard.DoctorCheck](); got != want {
		t.Fatalf("dashboard.DoctorCheck is %v, want %v", got, want)
	}
	var names []string
	for f := range want.Fields() {
		names = append(names, f.Name)
	}
	if !reflect.DeepEqual(names, []string{"Status", "Name", "Detail", "Next"}) {
		t.Fatalf("field order %v, want Status, Name, Detail, Next", names)
	}
	b, err := json.Marshal(Check{Status: StatusWarn, Name: "ffmpeg", Detail: "not found", Next: "Install ffmpeg."})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != `{"status":"warn","name":"ffmpeg","detail":"not found","next":"Install ffmpeg."}` {
		t.Fatal(got)
	}
}
