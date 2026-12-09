package mcp

import (
	"reflect"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

func TestClassValues(t *testing.T) {
	if ClassRead != "read" || ClassWrite != "write" || ClassSend != "send" || ClassHumanOnly != "human-only" {
		t.Fatal(ClassRead, ClassWrite, ClassSend, ClassHumanOnly)
	}
}

func TestClassify(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name, server string
		readOnly     bool
		destructive  *bool
		want         Class
	}{
		// The names of real servers.
		{"slack_list_channels", "slack", false, nil, ClassRead},
		{"slack_post_message", "slack", false, nil, ClassSend},
		{"chat_post_message", "slack", false, nil, ClassSend},
		{"notion-search", "notion", false, nil, ClassRead},
		{"API-post-search", "notion", false, nil, ClassRead},
		{"API-patch-page", "notion", false, nil, ClassWrite},
		{"get_charge", "stripe", false, nil, ClassRead},
		{"retrieve_refund", "stripe", false, nil, ClassRead},
		{"get_checkout_session", "stripe", false, nil, ClassRead},
		{"get_account", "stripe", false, nil, ClassRead},
		{"create_refund", "stripe", false, nil, ClassHumanOnly},
		{"create_invoice", "stripe", false, nil, ClassSend},
		{"transfer_issue", "github", false, nil, ClassWrite},
		{"delete_repository", "github", false, nil, ClassWrite},
		{"create_comment", "github", false, nil, ClassSend},
		{"add_collaborator", "github", false, nil, ClassHumanOnly},
		{"listIssues", "github", false, nil, ClassRead},
		{"send_email", "gmail", false, nil, ClassSend},
		{"create_draft", "gmail", false, nil, ClassWrite},
		{"delete_all_messages", "gmail", false, nil, ClassHumanOnly},

		// The human-only word sets.
		{"pay_invoice", "stripe", false, nil, ClassHumanOnly},
		{"checkout_cart", "shop", false, nil, ClassHumanOnly},
		{"send_money", "bank", false, nil, ClassHumanOnly},
		{"createRefund", "stripe", false, nil, ClassHumanOnly},
		{"invite_member", "slack", false, nil, ClassHumanOnly},
		{"rotate_key", "vault", false, nil, ClassHumanOnly},
		{"reveal_password", "vault", false, nil, ClassHumanOnly},
		{"reset_password", "auth", false, nil, ClassHumanOnly},
		{"purge_cache", "cdn", false, nil, ClassHumanOnly},
		{"empty_trash", "drive", false, nil, ClassHumanOnly},

		// The prefix drop and the HTTP method.
		{"post_search", "notion", false, nil, ClassSend},
		{"mcp_get_file", "fs", false, nil, ClassRead},
		{"get_stats", "sendgrid", false, nil, ClassRead},

		// The hints.
		{"get_thing", "x", false, &yes, ClassWrite},
		{"get_thing", "x", false, &no, ClassRead},
		{"conversations_history", "slack", true, nil, ClassRead},
		{"conversations_history", "slack", true, &yes, ClassWrite},
		{"conversations_history", "slack", false, nil, ClassWrite},
		{"update_status", "slack", true, nil, ClassWrite},
	}
	for _, c := range cases {
		if got := Classify(c.name, c.server, c.readOnly, c.destructive); got != c.want {
			d := "nil"
			if c.destructive != nil {
				d = map[bool]string{true: "true", false: "false"}[*c.destructive]
			}
			t.Errorf("Classify(%q, %q, %v, %s) = %q, want %q", c.name, c.server, c.readOnly, d, got, c.want)
		}
	}
}

func TestClassSourceValues(t *testing.T) {
	if SourceName != "name" || SourceHint != "hint" || SourceConfig != "config" ||
		SourceHumanOnly != "human-only" || SourceDefault != "default" {
		t.Fatal(SourceName, SourceHint, SourceConfig, SourceHumanOnly, SourceDefault)
	}
}

func TestClassOfSource(t *testing.T) {
	security.UpdatePolicy(func(p *security.Policy) { p.HumanOnly = []string{"mcp:gh.search_issues"} })
	t.Cleanup(security.ResetPolicy)
	yes := true
	for _, c := range []struct {
		def      ToolDef
		override map[string]string
		class    Class
		src      ClassSource
		ignored  bool
	}{
		{ToolDef{Name: "list_issues"}, nil, ClassRead, SourceName, false},
		// A read verb as the first word is the source, also when the server gives the hint.
		{ToolDef{Name: "list_issues", ReadOnly: true}, nil, ClassRead, SourceName, false},
		{ToolDef{Name: "summarize", ReadOnly: true}, nil, ClassRead, SourceHint, false},
		{ToolDef{Name: "summarize"}, nil, ClassWrite, SourceDefault, false},
		{ToolDef{Name: "summarize", ReadOnly: true, Destructive: &yes}, nil, ClassWrite, SourceDefault, false},
		{ToolDef{Name: "update_page", ReadOnly: true}, nil, ClassWrite, SourceDefault, false},
		{ToolDef{Name: "send_email"}, nil, ClassSend, SourceName, false},
		{ToolDef{Name: "create_draft"}, nil, ClassWrite, SourceName, false},
		{ToolDef{Name: "create_comment"}, nil, ClassSend, SourceName, false},
		{ToolDef{Name: "create_refund"}, map[string]string{"create_refund": "read"}, ClassHumanOnly, SourceHumanOnly, true},
		// The raise list wins over the read verb.
		{ToolDef{Name: "search_issues"}, nil, ClassHumanOnly, SourceHumanOnly, false},
		{ToolDef{Name: "summarize", ReadOnly: true}, map[string]string{"summarize": "read"}, ClassRead, SourceConfig, false},
		{ToolDef{Name: "summarize", ReadOnly: true}, map[string]string{"summarize": "write"}, ClassWrite, SourceConfig, false},
	} {
		class, src, ignored := ClassOf("gh", c.def, c.override)
		if class != c.class || src != c.src || ignored != c.ignored {
			t.Errorf("%+v %v: got %s %s %v, want %s %s %v", c.def, c.override, class, src, ignored, c.class, c.src, c.ignored)
		}
		// finalClass gives the same class and the same ignored value.
		if fc, fi := finalClass("gh", c.def, c.override); fc != class || fi != ignored {
			t.Errorf("%+v: finalClass gives %s %v", c.def, fc, fi)
		}
	}
}

func TestHintTools(t *testing.T) {
	defs := []ToolDef{{Name: "summarize", ReadOnly: true}, {Name: "list_issues", ReadOnly: true},
		{Name: "render", ReadOnly: true}, {Name: "export", ReadOnly: true}, {Name: "create_issue"}}
	got := HintTools("gh", defs, map[string]string{"export": "read"})
	if want := []string{"render", "summarize"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	// With no hint tool, the result is nil.
	if got := HintTools("gh", []ToolDef{{Name: "list_issues"}, {Name: "create_issue"}}, nil); got != nil {
		t.Fatalf("got %v", got)
	}
}
