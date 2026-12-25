package sessions

import "testing"

func TestPlainQuery(t *testing.T) {
	for _, tc := range []struct{ query, want string }{
		{`editor-write`, `"editor-write"`},
		{`2026-12-15`, `"2026-12-15"`},
		{`poc-v0.4`, `"poc-v0.4"`},
		{`v0.18 OR owners OR "config limits"`, `"v0.18" OR "owners" OR "config limits"`},
		{`alpha AND NOT beta`, `"alpha" NOT "beta"`},
		{`alpha OR OR beta`, `"alpha" OR "beta"`},
		{`handleUpdate(ctx)`, `"handleUpdate ctx"`},
		{`foo"bar`, `"foo bar"`},
		{`web-app AND "!!!"`, `"web-app"`},
		{`alpha*, web-app`, `"alpha ,"* "web-app"`},
		{`"foo bar"* c++`, `"foo bar"* "c++"`},
		{`"foo*" c++`, `"foo" "c++"`},
		{`docker --privileged`, `"docker" "--privileged"`},
		{`"open`, `"open"`},
		{`a AND`, `"a"`},
		{`OR a-b`, `"a-b"`},
		{`foo:bar`, `"foo:bar"`},
		{`(x`, `"x"`},
		{`tether NOT`, `"tether"`},
		{`"NEAR(a b)" c++`, `"NEAR a b" "c++"`},
		{`"-beta" c++`, `"-beta" "c++"`},
		{`"a AND b" (x`, `"a AND b" "x"`},
		{`web-app and not beta`, `"web-app" "and" "not" "beta"`},
		{`日本語-検索`, `"日本語-検索"`},
		{`note: web-app`, `"note:" "web-app"`},
		{`contents: web-app`, `"contents:" "web-app"`},
		{`content web-app`, `"content" "web-app"`},
		{`NEAR web-app`, `"NEAR" "web-app"`},
		{`near (web-app`, `"near" "web-app"`},
		{`"content" : web-app`, `"content" "web-app"`},
	} {
		if got, ok := plainQuery(tc.query); !ok || got != tc.want {
			t.Errorf("plainQuery(%q) = %q, %v; want %q, true", tc.query, got, ok, tc.want)
		}
	}
	for _, q := range []string{
		`alpha OR NOT beta`, `NOT alpha`, `AND NOT alpha`, `alpha -beta`, `alpha (-beta)`, `NEAR(web-app deploy, 5)`,
		`NEAR (web-app deploy)`, `(NEAR (web-app deploy)`, `content : web-app`, `content: web-app`, `Content:web-app`,
		`{content} : web-app`, `content :web-app`,
		`(alpha OR beta) AND c++`, `***`, `AND`, ``, "  ",
	} {
		if got, ok := plainQuery(q); ok || got != "" {
			t.Errorf("plainQuery(%q) = %q, %v; want no plain query", q, got, ok)
		}
	}
}
