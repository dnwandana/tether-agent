package app

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
)

// hooksAfterNew names the hooks of gateway.Deps that the gateway role sets after New:
// runGateway sets Doctor, AddTelegram sets LimitOwner and makes Deps set OwnerOf, and
// StartProbation sets TurnAnswered.
var hooksAfterNew = []string{"Doctor", "LimitOwner", "OwnerOf", "TurnAnswered"}

// hooksNilOnPurpose names the hooks that stay nil with the config of TestDepsHooksSet, with
// the reason.
var hooksNilOnPurpose = map[string]string{
	"Checkpoints": "checkpoints.enabled is false",
}

// TestDepsHooksSet builds the gateway role with the wiring of runGateway, in its order, and
// checks that no hook of the gateway deps stays nil by mistake.
func TestDepsHooksSet(t *testing.T) {
	url, _, _ := fakeBotAPI(t, true)
	a := gatewayApp(t, url, "telegram:\n  enabled: true\n  bot_token: T\n"+dashOn)
	runCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	a.Doctor = func(context.Context) ([]gateway.DoctorCheck, time.Time, bool) {
		return nil, time.Time{}, false
	}
	if _, err := a.AddTelegram(runCtx); err != nil {
		t.Fatal(err)
	}
	if ch, err := a.AddDashboard(runCtx, DashboardFuncs{}); err != nil || ch == nil {
		t.Fatal(ch, err)
	}
	a.StartProbation(runCtx, "test")
	d := a.Gateway().Deps
	for _, name := range hooksAfterNew {
		if reflect.ValueOf(d).Elem().FieldByName(name).IsNil() {
			t.Errorf("gateway.Deps.%s is nil. The gateway role sets it after New and before the first call of Gateway", name)
		}
	}
	checkHooks(t, "gateway.Deps", reflect.ValueOf(d).Elem())
	checkHooks(t, "gateway.LearnDeps", reflect.ValueOf(d.Learn).Elem())
}

// checkHooks fails for each nil func or interface field of v that hooksNilOnPurpose does not
// name.
func checkHooks(t *testing.T, typ string, v reflect.Value) {
	t.Helper()
	for i := range v.NumField() {
		f, name := v.Field(i), v.Type().Field(i).Name
		if k := f.Kind(); k != reflect.Func && k != reflect.Interface {
			continue
		}
		if _, ok := hooksNilOnPurpose[name]; ok {
			continue
		}
		if f.IsNil() {
			t.Errorf("%s.%s is nil. Set it in app, or name it in hooksNilOnPurpose with the reason", typ, name)
		}
	}
}
