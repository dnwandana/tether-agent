package security

import "testing"

func TestRuleText(t *testing.T) {
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = []string{"/srv/x/.env"} })
	for _, c := range []struct {
		id, want string
		ok       bool
	}{
		{CouldNotReadPatternID, "could not read the command", true},
		{ScriptPatternID, "run a Python script on the host", true},
		{"sudo_stdin", "sudo password on stdin", true},
		{"acp:edit", "coding agent permission", true},
		{"recursive_delete", "recursive delete", true},
		{"git_force_push", "git force push (rewrites remote history)", true},
		{"sqlite_client_state_db", "SQLite client on state.db", true},
		{"recursive_delete_home_directory", "recursive delete of home directory", true},
		{"read_process_environment", "read the environment of another process (it can hold secrets)", true},
		{"human_only_password_change", "password change", true},
		{"gateway_self_kill", "kill own gateway process", true},
		{"gateway_self_update_restart", "tether update --restart or --rollback inside the gateway", true},
		{"protected_path_write_srv_x_env", "write to protected path /srv/x/.env", true},
		{"protected_path_mention_srv_x_env", "the script names the protected path /srv/x/.env", true},
		{"old_rule_x", "", false},
		{"", "", false},
	} {
		got, ok := RuleText(c.id)
		if got != c.want || ok != c.ok {
			t.Errorf("RuleText(%q) = %q, %v; want %q, %v", c.id, got, ok, c.want, c.ok)
		}
	}
}
