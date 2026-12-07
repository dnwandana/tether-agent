package agent

import (
	"reflect"
	"testing"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// With no price service, Meta is the stamp of the result, as sessions.ResultMeta gives it.
func TestMetaStartsFromResultMeta(t *testing.T) {
	fp := scripted(text("ok"))
	a, _ := newAgent(t, fp)
	a.Prices = nil
	out := provider.Result{Provider: "fallback", Model: "m2", FinishReason: "stop",
		Usage: provider.Usage{InputTokens: 10, OutputTokens: 5}}
	if got, want := a.Meta(fp, out), sessions.ResultMeta(fp, out); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
