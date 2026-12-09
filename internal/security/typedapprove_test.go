package security

import "testing"

func TestTypedApproveAnswers(t *testing.T) {
	for _, c := range []struct {
		humanOnly, tapOnly, all bool
		want                    bool
	}{
		{false, false, false, true},
		{false, false, true, true},
		// A typed approve with no "all" answers one human-only request, as today.
		{true, false, false, true},
		// "/approve all" leaves a human-only request open, as today.
		{true, false, true, false},
		// No typed approve answers a tap-only request.
		{false, true, false, false},
		{false, true, true, false},
		{true, true, false, false},
		{true, true, true, false},
	} {
		if got := TypedApproveAnswers(c.humanOnly, c.tapOnly, c.all); got != c.want {
			t.Errorf("TypedApproveAnswers(%v, %v, %v) = %v, want %v", c.humanOnly, c.tapOnly, c.all, got, c.want)
		}
	}
}

func TestApprovalRequestNewFields(t *testing.T) {
	if JobCardScript != "script" || JobCardDraft != "draft" {
		t.Fatal(JobCardScript, JobCardDraft)
	}
	req := ApprovalRequest{
		TapOnly:  true,
		JobCard:  JobCardScript,
		PinPath2: "/usr/bin/python3",
		PinHash2: "ab12",
		ACPKind:  "execute",
	}
	// The zero value of each field means the present behavior.
	var zero ApprovalRequest
	if zero.TapOnly || zero.JobCard != "" || zero.PinPath2 != "" || zero.PinHash2 != "" || zero.ACPKind != "" {
		t.Fatalf("%+v", zero)
	}
	if !req.TapOnly || req.JobCard != "script" || req.PinPath2 == "" || req.PinHash2 == "" || req.ACPKind != "execute" {
		t.Fatalf("%+v", req)
	}
}
