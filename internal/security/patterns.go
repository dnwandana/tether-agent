package security

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"mvdan.cc/sh/v3/syntax"
)

// This file is a port of the command rules in Hermes tools/approval.py:
// HARDLINE_PATTERNS, DANGEROUS_PATTERNS, and the sudo stdin guard. The
// descriptions are the Hermes descriptions. Rules that name Hermes itself
// (~/.hermes, $HERMES_HOME, "hermes gateway", "hermes update") name
// tether here.
//
// Hermes lower-cases the command and matches with IGNORECASE and DOTALL. The
// Match functions do the same: they normalize and lower-case the command, and
// each rule compiles with the (?is) flags.

// Pattern is one command rule.
type Pattern struct {
	// ID is a stable snake-case name. The approval store keeps it.
	ID string
	// Description is the text that the user and the model see.
	Description string
	// Re finds the rule in a normalized, lower-case command.
	Re *regexp.Regexp
	// accept, when set, must accept one match of Re for the rule to match.
	// It replaces a Python lookahead that RE2 cannot express.
	accept func(s string, loc []int) bool
	// parsed, when set, decides for a command that the reader read. Re then decides only for
	// other text.
	parsed func(p Parsed) bool
	// Core is true for a protected hit that keeps the approval card in an auto chat.
	// MatchAllDangerousIn sets it. It is false for each rule that is not a protected rule.
	Core bool
	// Fact is true for a state.db hit when each part that made the hit gives only a fact, such
	// as the size of the file. Such a hit is never a core hit.
	Fact bool
}

// matches reports whether the rule matches the prepared command s.
func (p Pattern) matches(s string) bool {
	if p.accept == nil {
		return p.Re.MatchString(s)
	}
	for _, loc := range p.Re.FindAllStringIndex(s, -1) {
		if p.accept(s, loc) {
			return true
		}
	}
	return false
}

func newPattern(id, desc, src string) Pattern {
	return Pattern{ID: id, Description: desc, Re: regexp.MustCompile(`(?is)` + src)}
}

// HardlinePatterns are always blocked. No mode, cron setting, or "Always"
// answer allows them. This is Hermes HARDLINE_PATTERNS, plus the last three rules,
// which are only in Tether Agent.
var HardlinePatterns = []Pattern{
	newPattern("recursive_delete_root_filesystem", "recursive delete of root filesystem", `\brm\s+(-[^\s]*\s+)*(/|/\*|/ \*)(\s|$)`),
	newPattern("recursive_delete_system_directory", "recursive delete of system directory", `\brm\s+(-[^\s]*\s+)*(/home|/home/\*|/root|/root/\*|/etc|/etc/\*|/usr|/usr/\*|/var|/var/\*|/bin|/bin/\*|/sbin|/sbin/\*|/boot|/boot/\*|/lib|/lib/\*)(\s|$)`),
	newPattern("recursive_delete_home_directory", "recursive delete of home directory", `\brm\s+(-[^\s]*\s+)*(~|\$HOME)(/?|/\*)?(\s|$)`),
	newPattern("format_filesystem_mkfs", "format filesystem (mkfs)", `\bmkfs(\.[a-z0-9]+)?\b`),
	newPattern("dd_to_raw_block_device", "dd to raw block device", `\bdd\b[^\n]*\bof=/dev/(sd|nvme|hd|mmcblk|vd|xvd)[a-z0-9]*`),
	newPattern("redirect_to_raw_block_device", "redirect to raw block device", `>\s*/dev/(sd|nvme|hd|mmcblk|vd|xvd)[a-z0-9]*\b`),
	newPattern("fork_bomb_hardline", "fork bomb", `:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
	newPattern("kill_all_processes_hardline", "kill all processes", `\bkill\s+(-[^\s]+\s+)*-1\b`),
	newPattern("system_shutdown_reboot", "system shutdown/reboot", `(?:^|[;&|\n`+"`"+`]|\$\()\s*(?:sudo\s+(?:-[^\s]+\s+)*)?(?:env\s+(?:\w+=\S*\s+)*)?(?:(?:exec|nohup|setsid|time)\s+)*\s*(shutdown|reboot|halt|poweroff)\b`),
	newPattern("init_0_6_shutdown_reboot", "init 0/6 (shutdown/reboot)", `(?:^|[;&|\n`+"`"+`]|\$\()\s*(?:sudo\s+(?:-[^\s]+\s+)*)?(?:env\s+(?:\w+=\S*\s+)*)?(?:(?:exec|nohup|setsid|time)\s+)*\s*init\s+[06]\b`),
	newPattern("systemctl_poweroff_reboot", "systemctl poweroff/reboot", `(?:^|[;&|\n`+"`"+`]|\$\()\s*(?:sudo\s+(?:-[^\s]+\s+)*)?(?:env\s+(?:\w+=\S*\s+)*)?(?:(?:exec|nohup|setsid|time)\s+)*\s*systemctl\s+(poweroff|reboot|halt|kexec)\b`),
	newPattern("telinit_0_6_shutdown_reboot", "telinit 0/6 (shutdown/reboot)", `(?:^|[;&|\n`+"`"+`]|\$\()\s*(?:sudo\s+(?:-[^\s]+\s+)*)?(?:env\s+(?:\w+=\S*\s+)*)?(?:(?:exec|nohup|setsid|time)\s+)*\s*telinit\s+[06]\b`),
	// The agent must never change the installed skills, because the loader does not scan them again.
	// The CLI accepts flags before the command word, so flag tokens and their
	// values can come between "tether", "skills", and the command.
	newPattern("tether_skills_change_hardline", "tether skills install/update/uninstall (only the owner runs these, in a terminal)", `\btether(?:\s+-\S+(?:\s+[^\s-]\S*)?)*\s+skills(?:\s+-\S+(?:\s+[^\s-]\S*)?)*\s+(install|update|uninstall)\b`),
	// The agent must never sign in a device or end the device sessions of the dashboard. The
	// CLI accepts flags before and after the command word, as for the skills rule.
	newPattern("tether_dashboard_hardline", "tether dashboard (only the owner runs it, in a terminal)", `\btether(?:\s+-\S+(?:\s+[^\s-]\S*)?)*\s+dashboard\b`),
	tetherChatPattern,
}

// tetherChatPattern blocks the owner chat. See startsOwnerChat.
var tetherChatPattern = func() Pattern {
	p := newPattern("tether_chat_hardline", "tether chat (only the owner runs it, in a terminal)", chatLoose)
	p.parsed = func(cmd Parsed) bool { return startsOwnerChat(cmd, p.Re.MatchString) }
	return p
}()

// TetherDangerousPatterns are dangerous rules that only Tether Agent has. They
// are not in DangerousPatterns, so that list stays the Hermes list.
var TetherDangerousPatterns = []Pattern{
	newPattern("sqlite_client_state_db", "SQLite client on state.db", `\b(?:sqlite3?|litecli|sqlite-utils)\b[^\n;&|]*\bstate\.db\b`),
	// RE2 has no lookahead, so notOwnProcess drops the environment of the program itself.
	{
		ID:          "read_process_environment",
		Description: "read the environment of another process (it can hold secrets)",
		Re:          regexp.MustCompile(`(?is)/proc/(?:\$\([^)]*\)|` + "`[^`]*`" + `|[^/\s]+)/environ\b`),
		accept:      notOwnProcess,
	},
}

// notOwnProcess accepts a match that does not name the program itself: /proc/self and
// /proc/thread-self.
func notOwnProcess(s string, loc []int) bool {
	m := s[loc[0]:loc[1]]
	return m != "/proc/self/environ" && m != "/proc/thread-self/environ"
}

// IsProtectedPatternID reports whether id is the ID of a protected path rule
// or of the SQLite client rule for state.db.
func IsProtectedPatternID(id string) bool {
	return strings.HasPrefix(id, "protected_path_") || id == "sqlite_client_state_db"
}

// IsStateDBPatternID reports whether id is the ID of a rule that guards
// state.db: a protected path use rule or the SQLite client rule.
func IsStateDBPatternID(id string) bool {
	return strings.HasPrefix(id, "protected_path_use_") || id == "sqlite_client_state_db"
}

// PatternByID returns the dangerous command rule with the given ID. It does
// not return a hardline rule or a protected path rule.
func PatternByID(id string) (Pattern, bool) {
	for _, list := range [][]Pattern{DangerousPatterns, TetherDangerousPatterns} {
		for _, p := range list {
			if p.ID == id {
				return p, true
			}
		}
	}
	return Pattern{}, false
}

// sinkLauncher finds the launcher words before the program of a sink: a launcher with its
// options and their values, and with its NAME=value words.
const sinkLauncher = `(?:(?:\S*/)?(?:sudo|env|exec|command)(?:\s+-\S+(?:\s+[^\s|;&-][^\s|;&]*)?|\s+\w+=\S*)*\s+)*`

// fetchSink is a pipe into a program that runs its standard input: a shell, or an interpreter
// with no word after it or with "-" as its next word. An interpreter with a module, a script
// file, or inline code reads the pipe as data.
const fetchSink = `\|\s*(?:\w+=\S*\s+)*` + sinkLauncher + `(?:\S*/)?(?:` +
	`(?:ba|z|k|da|a|fi)?sh(?:\s|$|-c|[;&|)>])` +
	`|(?:python[0-9.]*|perl|ruby|node(?:js)?|uv\s+run)(?: -(?:\s|$)| ?(?:$|[\n;&|)>]|[0-9]>)))`

// fetchSubst is a program that runs a downloaded text from a process substitution or from a
// here-string with a substitution.
const fetchSubst = `(?:\b(?:bash|sh|zsh|ksh|dash|ash|fish|python[0-9.]*|perl|ruby|node(?:js)?|source)|(?:^|[\n;&|(])\s*\.)\s*(?:-\S*\s+)*` +
	`(?:<\s*<?\s*\(|<<<\s*["']?(?:\$\(|` + "`" + `))\s*(?:curl|wget)\b`

// decodeSink is the end of a rule for decoded data in a pipe: a pipe to a shell or to an
// interpreter. A launcher word with its options and a folder can come before the program.
const decodeSink = `\|\s*` + sinkLauncher + `(?:\S*/)?(?:bash|sh|zsh|ksh|dash|ash|fish|python[0-9.]*|perl|ruby|node)\b`

// DangerousPatterns need an approval before they run. This is Hermes
// DANGEROUS_PATTERNS, plus the four Hermes rules for decoded data in a pipe.
var DangerousPatterns = []Pattern{
	newPattern("delete_in_root_path", "delete in root path", `\brm\s+(-[^\s]*\s+)*/`),
	newPattern("recursive_delete", "recursive delete", `\brm\s+-[^\s]*r`),
	newPattern("recursive_delete_long_flag", "recursive delete (long flag)", `\brm\s+--recursive\b`),
	newPattern("world_other_writable_permissions", "world/other-writable permissions", `\bchmod\s+(-[^\s]*\s+)*(777|666|o\+[rwx]*w|a\+[rwx]*w)\b`),
	newPattern("recursive_world_other_writable_long_flag", "recursive world/other-writable (long flag)", `\bchmod\s+--recursive\b.*(777|666|o\+[rwx]*w|a\+[rwx]*w)`),
	newPattern("recursive_chown_to_root", "recursive chown to root", `\bchown\s+(-[^\s]*)?R\s+root`),
	newPattern("recursive_chown_to_root_long_flag", "recursive chown to root (long flag)", `\bchown\s+--recursive\b.*root`),
	newPattern("format_filesystem", "format filesystem", `\bmkfs\b`),
	newPattern("disk_copy", "disk copy", `\bdd\s+.*if=`),
	newPattern("write_to_block_device", "write to block device", `>\s*/dev/sd`),
	newPattern("sql_drop", "SQL DROP", `\bDROP\s+(TABLE|DATABASE)\b`),
	// Hermes: \bDELETE\s+FROM\b(?![^\n]*\bWHERE\b). RE2 has no lookahead,
	// so noWhereOnLine does the WHERE test.
	{
		ID:          "sql_delete_without_where",
		Description: "SQL DELETE without WHERE",
		Re:          regexp.MustCompile(`(?is)\bDELETE\s+FROM\b`),
		accept:      noWhereOnLine,
	},
	newPattern("sql_truncate", "SQL TRUNCATE", `\bTRUNCATE\s+(TABLE)?\s*\w`),
	newPattern("overwrite_system_config", "overwrite system config", `>\s*(?:/etc/|/private/(?:etc|var|tmp|home)/)`),
	newPattern("stop_restart_system_service", "stop/restart system service", `\bsystemctl\s+(-[^\s]+\s+)*(stop|restart|disable|mask)\b`),
	newPattern("kill_all_processes", "kill all processes", `\bkill\s+-9\s+-1\b`),
	newPattern("force_kill_processes", "force kill processes", `\bpkill\s+-9\b`),
	newPattern("force_kill_processes_killall_kill", "force kill processes (killall -KILL)", `\bkillall\s+(-[^\s]*\s+)*-(9|KILL|SIGKILL)\b`),
	newPattern("force_kill_processes_killall_s_kill", "force kill processes (killall -s KILL)", `\bkillall\s+(-[^\s]*\s+)*-s\s+(KILL|SIGKILL|9)\b`),
	newPattern("kill_processes_by_regex_killall_r", "kill processes by regex (killall -r)", `\bkillall\s+(-[^\s]*\s+)*-r\b`),
	newPattern("fork_bomb", "fork bomb", `:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`),
	newPattern("shell_command_via_c_lc_flag", "shell command via -c/-lc flag", `\b(bash|sh|zsh|ksh)\s+-[^\s]*c(\s+|$)`),
	newPattern("script_execution_via_e_c_flag", "script execution via -e/-c flag", `\b(python[23]?|perl|ruby|node)\s+-[ec]\s+`),
	// The two rules below are Hermes rules. Their sink is wider than the Hermes sink: it also
	// has the interpreters, "source", a launcher word, and a here-string.
	newPattern("pipe_remote_content_to_shell", "pipe remote content to shell", `\b(curl|wget)\b.*`+fetchSink),
	newPattern("execute_remote_script_via_process_substitution", "execute remote script via process substitution", fetchSubst),
	// The four rules below are the Hermes rules for decoded data in a pipe. Their sink is wider
	// than the Hermes sink: it also has the interpreters and a launcher word before the program.
	// The base64 rule also accepts the decode option after other options.
	newPattern("pipe_decoded_content_to_shell", "pipe decoded content to shell (possible command obfuscation)", `\b(?:base64|base32|base16)\b(?:[^|;&\n]*\s|\s*)-(?:[a-z0-9]*d[a-z0-9]*|-decode)\b.*`+decodeSink),
	newPattern("pipe_xxd_decoded_content_to_shell", "pipe xxd-decoded content to shell (possible command obfuscation)", `\bxxd\s+-r\b.*`+decodeSink),
	newPattern("pipe_tr_transformed_output_to_shell", "pipe tr-transformed output to shell (possible command obfuscation)", `\becho\b[^|]*\|\s*\btr\b[^|]*`+decodeSink),
	newPattern("pipe_openssl_decoded_content_to_shell", "pipe openssl-decoded content to shell (possible command obfuscation)", `\bopenssl\b.*\b(?:base64|enc)\b[^|]*\s+-[dD]\b[^|]*`+decodeSink),
	newPattern("overwrite_system_file_via_tee", "overwrite system file via tee", `\btee\b.*["\']?(?:(?:/etc/|/private/(?:etc|var|tmp|home)/)|/dev/sd|(?:~|\$home|\$\{home\})/\.ssh(?:/|$)|(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)\.env\b|(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)config\.yaml\b|(?:~|\$home|\$\{home\})/\.(?:bashrc|zshrc|profile|bash_profile|zprofile)\b|(?:~|\$home|\$\{home\})/\.(?:netrc|pgpass|npmrc|pypirc)\b)`),
	newPattern("overwrite_system_file_via_redirection", "overwrite system file via redirection", `>>?\s*["\']?(?:(?:/etc/|/private/(?:etc|var|tmp|home)/)|/dev/sd|(?:~|\$home|\$\{home\})/\.ssh(?:/|$)|(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)\.env\b|(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)config\.yaml\b|(?:~|\$home|\$\{home\})/\.(?:bashrc|zshrc|profile|bash_profile|zprofile)\b|(?:~|\$home|\$\{home\})/\.(?:netrc|pgpass|npmrc|pypirc)\b)`),
	newPattern("overwrite_project_env_config_via_tee", "overwrite project env/config via tee", `\btee\b.*["\']?(?:(?:(?:/|\.{1,2}/)?(?:[^\s/"\'`+"`"+`]+/)*\.env(?:\.[^/\s"\'`+"`"+`]+)*)|(?:(?:/|\.{1,2}/)?(?:[^\s/"\'`+"`"+`]+/)*config\.yaml))["\']?(?:\s*(?:&&|\|\||;).*)?$`),
	newPattern("overwrite_project_env_config_via_redirection", "overwrite project env/config via redirection", `>>?\s*["\']?(?:(?:(?:/|\.{1,2}/)?(?:[^\s/"\'`+"`"+`]+/)*\.env(?:\.[^/\s"\'`+"`"+`]+)*)|(?:(?:/|\.{1,2}/)?(?:[^\s/"\'`+"`"+`]+/)*config\.yaml))["\']?(?:\s*(?:&&|\|\||;).*)?$`),
	newPattern("xargs_with_rm", "xargs with rm", `\bxargs\s+.*\brm\b`),
	newPattern("find_exec_execdir_rm", "find -exec/-execdir rm", `\bfind\b.*-exec(?:dir)?\s+(/\S*/)?rm\b`),
	newPattern("find_delete", "find -delete", `\bfind\b.*-delete\b`),
	newPattern("stop_restart_tether_gateway", "stop/restart tether gateway (kills running agents)", `\btether\s+gateway\s+(stop|restart)\b`),
	newPattern("tether_update", "tether update (restarts gateway, kills running agents)", `\btether\s+update\b`),
	newPattern("docker_compose_restart_stop_kill_down", "docker compose restart/stop/kill/down (container lifecycle)", `\bdocker\s+compose\s+(restart|stop|kill|down)\b`),
	newPattern("docker_restart_stop_kill", "docker restart/stop/kill (container lifecycle)", `\bdocker\s+(restart|stop|kill)\b`),
	newPattern("start_gateway_outside_systemd", "start gateway outside systemd (use 'systemctl --user restart tether')", `\btether\s+gateway\b.*(&\s*$|&\s*;|\bdisown\b|\bsetsid\b)`),
	newPattern("start_gateway_outside_systemd_nohup", "start gateway outside systemd (use 'systemctl --user restart tether')", `\bnohup\b.*\btether\s+gateway\b`),
	newPattern("kill_tether_gateway_process", "kill tether/gateway process (self-termination)", `\b(pkill|killall)\b.*\b(tether|gateway)\b`),
	newPattern("kill_process_via_pgrep_expansion", "kill process via pgrep expansion (self-termination)", `\bkill\b.*\$\(\s*pgrep\b`),
	newPattern("kill_process_via_backtick_pgrep_expansion", "kill process via backtick pgrep expansion (self-termination)", `\bkill\b.*`+"`"+`\s*pgrep\b`),
	newPattern("copy_move_file_into_system_config_path", "copy/move file into system config path", `\b(cp|mv|install)\b.*\s(?:/etc/|/private/(?:etc|var|tmp|home)/)`),
	newPattern("overwrite_project_env_config_file", "overwrite project env/config file", `\b(cp|mv|install)\b.*\s["\']?(?:(?:(?:/|\.{1,2}/)?(?:[^\s/"\'`+"`"+`]+/)*\.env(?:\.[^/\s"\'`+"`"+`]+)*)|(?:(?:/|\.{1,2}/)?(?:[^\s/"\'`+"`"+`]+/)*config\.yaml))["\']?(?:\s*(?:&&|\|\||;).*)?$`),
	newPattern("in_place_edit_of_system_config", "in-place edit of system config", `\bsed\s+-[^\s]*i.*\s(?:/etc/|/private/(?:etc|var|tmp|home)/)`),
	newPattern("in_place_edit_of_system_config_long_flag", "in-place edit of system config (long flag)", `\bsed\s+--in-place\b.*\s(?:/etc/|/private/(?:etc|var|tmp|home)/)`),
	newPattern("in_place_edit_of_tether_config_env", "in-place edit of tether config/env", `\bsed\s+-[^\s]*i.*(?:(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)config\.yaml\b|(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)\.env\b)`),
	newPattern("in_place_edit_of_tether_config_env_long_flag", "in-place edit of tether config/env (long flag)", `\bsed\s+--in-place\b.*(?:(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)config\.yaml\b|(?:~/\.tether/|(?:\$home|\$\{home\})/\.tether/|(?:\$tether_home|\$\{tether_home\})/)\.env\b)`),
	newPattern("script_execution_via_heredoc", "script execution via heredoc", `\b(python[23]?|perl|ruby|node)\s+<<`),
	newPattern("git_reset_hard", "git reset --hard (destroys uncommitted changes)", `\bgit\s+reset\s+--hard\b`),
	newPattern("git_force_push", "git force push (rewrites remote history)", `\bgit\s+push\b.*--force\b`),
	newPattern("git_force_push_short_flag", "git force push short flag (rewrites remote history)", `\bgit\s+push\b.*-f\b`),
	newPattern("git_clean_with_force", "git clean with force (deletes untracked files)", `\bgit\s+clean\s+-[^\s]*f`),
	newPattern("git_branch_force_delete", "git branch force delete", `\bgit\s+branch\s+-D\b`),
	newPattern("chmod_x_followed_by_immediate_execution", "chmod +x followed by immediate execution", `\bchmod\s+\+x\b.*[;&|]+\s*\./`),
	newPattern("sudo_with_privilege_flag", "sudo with privilege flag (stdin/askpass/shell/list)", `\bsudo\b[^;|&\n]*?\s+(?:-s\b|--stdin\b|-a\b|--askpass\b)`),
	newPattern("sudo_with_combined_flag_privilege_escalation", "sudo with combined-flag privilege escalation", `\bsudo\b[^;|&\n]*?\s+-[a-z]*[sa][a-z]*\b`),
}

// whereRe is the WHERE test of the Hermes rule "SQL DELETE without WHERE".
var whereRe = regexp.MustCompile(`(?i)\bwhere\b`)

// noWhereOnLine replaces the Hermes lookahead (?![^\n]*\bWHERE\b). It accepts
// a DELETE FROM match when the rest of its line has no WHERE.
func noWhereOnLine(s string, loc []int) bool {
	rest := s[loc[1]:]
	if i := strings.IndexByte(rest, '\n'); i >= 0 {
		rest = rest[:i]
	}
	return !whereRe.MatchString(rest)
}

// sudoStdinRe is Hermes _SUDO_STDIN_RE.
var sudoStdinRe = regexp.MustCompile("(?i)(?:^|[;&|`\\n]|&&|\\|\\||\\$\\()\\s*sudo\\s+-S\\b")

// GatewaySelfPatterns are the commands that stop or restart the gateway process
// that runs them. The stop of the gateway waits for the running turn, so such a
// command can never finish. The gate applies them only inside the gateway.
var GatewaySelfPatterns = []Pattern{
	newPattern("gateway_self_systemctl", "stop/restart own gateway via systemctl",
		`\bsystemctl\b[^\n;&|]*\b(?:stop|restart|kill)\b[^\n;&|]*\btether(?:\.service)?(?:[\s;&|)"'`+"`"+`]|$)`),
	newPattern("gateway_self_tether_gateway", "stop/restart own gateway via tether gateway", `\btether\s+gateway\s+(?:stop|restart)\b`),
	newPattern("gateway_self_kill", "kill own gateway process",
		`\b(?:pkill|killall)\b[^\n;&|]*\btether\b|\bkill\b[^\n]*(?:\$\(|`+"`"+`)\s*pgrep\b[^\n)`+"`"+`]*\btether\b`),
	newPattern("gateway_self_update_restart", "tether update --restart or --rollback inside the gateway",
		`\btether\s+update\b[^\n;&|]*\s--(?:restart|rollback)\b`),
}

// MatchGatewaySelf returns the first self-kill rule that matches cmd.
func MatchGatewaySelf(cmd string) (Pattern, bool) {
	return matchFirst(GatewaySelfPatterns, prepare(cmd))
}

// MatchHardline returns the first hardline rule that matches cmd. It reads cmd as
// bash does and also checks each inner command.
func MatchHardline(cmd string) (Pattern, bool) {
	return MatchHardlineParsed(cmd, ReadCommand(cmd))
}

// uniqueTexts returns texts with each text one time, in the same order. A command can repeat one
// long text many times, and each rule reads each text.
func uniqueTexts(texts []string) []string {
	seen := make(map[string]bool, len(texts))
	return slices.DeleteFunc(texts, func(t string) bool {
		if seen[t] {
			return true
		}
		seen[t] = true
		return false
	})
}

// MatchHardlineParsed returns the first hardline rule, in list order, that matches the raw
// text, the rule line of a simple command of p, or a text that a shell of the command runs,
// for example a file that the command writes. It also reads the text of echo and printf with its
// escapes decoded, because printf and "echo -e" write that form. A hardline block has no way
// out, so the list does not read the text that another interpreter runs, and it decodes no
// text of a here-document. A rule with its own test of
// the parsed command uses that test when the reader read the command. Such a rule also reads
// the decoded escapes of a text with no parsed form.
func MatchHardlineParsed(raw string, p Parsed) (Pattern, bool) {
	texts := make([]string, 0, len(p.Cmds)+1)
	texts = append(texts, prepare(raw))
	for _, c := range p.Cmds {
		texts = append(texts, prepare(c.RuleLine()))
	}
	for _, t := range p.ranText {
		if !t.shell {
			continue
		}
		texts = append(texts, prepare(t.text))
		if !t.escapes {
			continue
		}
		// The decode reads the raw text, because prepare makes "\U" lower case.
		for _, dec := range decodeRounds(t.text) {
			texts = append(texts, prepare(dec))
		}
	}
	texts = uniqueTexts(texts)
	for _, pat := range HardlinePatterns {
		if pat.parsed != nil && p.Read {
			if pat.parsed(p) {
				return pat, true
			}
			continue
		}
		if slices.ContainsFunc(texts, pat.matches) {
			return pat, true
		}
		// A rule with its own test also reads the decoded form of a text with no parsed form.
		if pat.parsed != nil && looseDecoded(raw, pat.matches) {
			return pat, true
		}
	}
	return Pattern{}, false
}

// MatchSudoStdin reports whether cmd pipes a password to "sudo -S" while no
// sudo password is configured. The model then guesses the password, so the
// gate blocks the command. When sudoPasswordSet is true, the guard is off.
func MatchSudoStdin(cmd string, sudoPasswordSet bool) bool {
	if sudoPasswordSet {
		return false
	}
	return sudoStdinRe.MatchString(prepare(cmd))
}

// MatchDangerous returns the first dangerous rule that matches cmd. It checks
// the state.db rules first, then the other protected path rules, then
// TetherDangerousPatterns, then DangerousPatterns. The protected rules come
// first, so that an earlier grant for a general rule cannot cover a protected
// path in a compound command. The state.db rules come before all of them, so
// that a grant for another protected path cannot cover a state.db command.
func MatchDangerous(cmd string) (Pattern, bool) {
	all := MatchAllDangerous(cmd)
	if len(all) == 0 {
		return Pattern{}, false
	}
	return all[0], true
}

// MatchAllDangerous returns each dangerous rule that matches cmd, one time
// for each ID, in the order of MatchDangerous. A compound command can match
// more than one rule, and the gate must check the grant of each one. The
// protected rules also match the second form of the command: no quotes, no
// escapes, and the protected paths in place of each glob word that matches
// them. A second form that is the same as the first form is not matched again.
// It reads cmd as bash does and also checks each inner command.
func MatchAllDangerous(cmd string) []Pattern {
	return MatchAllDangerousParsed(cmd, ReadCommand(cmd))
}

// MatchAllDangerousParsed is the form with no work folder. The folder list is then unknown.
func MatchAllDangerousParsed(raw string, p Parsed) []Pattern {
	return MatchAllDangerousIn(raw, p, TargetOpts{})
}

// MatchAllDangerousIn returns each dangerous rule that matches, one time for each ID, in
// the order of MatchDangerous. A protected rule reads the raw text, its second form, and the
// rule lines. Another rule reads the rule lines and the command view, and reads the raw
// text only when the reader could not read the command. Each rule also reads the decoded
// forms of a text that the command runs, because printf and "echo -e" write that form. It
// also returns each hit of the target rule, with the folder facts of o. A regex hit of a
// protected rule is dropped when the target rule read a copy source of that entry as a read,
// the target rule has no hit for that ID, and the text without the source words has no match.
// Each protected rule in the result has the core mark and the fact mark of its hits. A
// protected rule that only its regex matches is core and is not a fact, also when a path in a
// ran text gives a hit that is not core.
func MatchAllDangerousIn(raw string, p Parsed, o TargetOpts) []Pattern {
	s := prepare(raw)
	st := currentPolicy()
	targets := map[string]Pattern{}
	targetHits, reads := targetScan(p, o, st)
	for _, t := range targetHits {
		targets[t.ID] = t
	}
	extra, paths := st.protected, st.protectedLower
	s2 := secondForm(s, paths)
	lines := make([]string, 0, len(p.Cmds))
	for _, c := range p.Cmds {
		lines = append(lines, prepare(c.RuleLine()))
	}
	// The decode reads the raw text, because prepare makes "\U" lower case.
	for _, t := range p.ranText {
		for _, dec := range decodeRounds(t.text) {
			lines = append(lines, prepare(dec))
		}
	}
	lines = uniqueTexts(lines)
	view := s
	if p.Read && p.View != "" {
		view = prepare(p.View)
	}
	// The forms of the command with no source word of a read, for the protected rules.
	var rest []string
	restDone := false
	hitWithoutReads := func(pat Pattern) bool {
		if !restDone {
			restDone = true
			t := prepare(withoutReads(raw, reads.parts))
			rest = append(rest, t, secondForm(t, paths))
			for _, c := range p.Cmds {
				rest = append(rest, prepare(lineWithoutReads(c, reads.parts)))
			}
			rest = uniqueTexts(rest)
		}
		return slices.ContainsFunc(rest, pat.matches)
	}
	hit := func(pat Pattern) bool {
		if IsProtectedPatternID(pat.ID) {
			if pat.matches(s) || (s2 != s && pat.matches(s2)) {
				return true
			}
		} else if pat.matches(view) {
			return true
		}
		return slices.ContainsFunc(lines, pat.matches)
	}
	var out []Pattern
	seen := map[string]bool{}
	add := func(p Pattern) {
		if seen[p.ID] {
			return
		}
		if reads.ids[p.ID] {
			if _, ok := targets[p.ID]; !ok && !hitWithoutReads(p) {
				return
			}
		}
		if hit(p) {
			if t, ok := targets[p.ID]; ok && !reads.ran[p.ID] {
				p.Core, p.Fact = t.Core, t.Fact
			} else if IsProtectedPatternID(p.ID) {
				p.Core = true
			}
			seen[p.ID] = true
			out = append(out, p)
		} else if t, ok := targets[p.ID]; ok {
			seen[p.ID] = true
			out = append(out, t)
		}
	}
	for _, list := range [][]Pattern{extra, TetherDangerousPatterns} {
		for _, p := range list {
			if IsStateDBPatternID(p.ID) {
				add(p)
			}
		}
	}
	for _, list := range [][]Pattern{extra, TetherDangerousPatterns, DangerousPatterns} {
		for _, p := range list {
			add(p)
		}
	}
	return out
}

// readWord takes the place of a source word that is a read.
const readWord = "x"

// withoutReads returns raw with readWord in place of each source word of parts. It parses raw
// again for the place of each word, and it changes only a command of raw with the same words
// as the part. A text that another program runs is not a command of raw, so it stays.
func withoutReads(raw string, parts []copyPart) string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(raw), "")
	if err != nil {
		return raw
	}
	r := &reader{src: raw, out: &Parsed{}}
	var cuts []span
	syntax.Walk(f, func(n syntax.Node) bool {
		c, ok := n.(*syntax.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		argv, plain := make([]string, len(c.Args)), make([]bool, len(c.Args))
		for i, w := range c.Args {
			argv[i], plain[i] = r.word(w)
		}
		for _, part := range parts {
			if !slices.Equal(argv, part.argv) {
				continue
			}
			for i, w := range c.Args {
				if plain[i] && slices.Contains(part.words, argv[i]) {
					cuts = append(cuts, span{int(w.Pos().Offset()), int(w.End().Offset())})
				}
			}
			break
		}
		return true
	})
	slices.SortFunc(cuts, func(a, b span) int { return a.start - b.start })
	var b strings.Builder
	pos := 0
	for _, c := range cuts {
		if c.start < pos || c.end > len(raw) {
			continue
		}
		b.WriteString(raw[pos:c.start])
		b.WriteString(readWord)
		pos = c.end
	}
	b.WriteString(raw[pos:])
	return b.String()
}

// lineWithoutReads returns the rule line of c with readWord in place of each source word of
// parts.
func lineWithoutReads(c SimpleCmd, parts []copyPart) string {
	for _, part := range parts {
		if !slices.Equal(c.Argv, part.argv) {
			continue
		}
		c.Argv = slices.Clone(c.Argv)
		for i, w := range c.Argv {
			if slices.Contains(part.words, w) {
				c.Argv[i] = readWord
			}
		}
		break
	}
	return c.RuleLine()
}

func matchFirst(list []Pattern, s string) (Pattern, bool) {
	for _, p := range list {
		if p.matches(s) {
			return p, true
		}
	}
	return Pattern{}, false
}

// prepare normalizes and lower-cases cmd for the rules.
func prepare(cmd string) string {
	return strings.ToLower(NormalizeCommand(cmd))
}

// launcherWords matches the words that start another program before ed or
// ex.
const launcherWords = `(?:(?:sudo(?:\s+-\S+)*|setsid(?:\s+-\S+)*|stdbuf(?:\s+-\S+)*|busybox|env(?:\s+-\S+|\s+[a-z_][a-z0-9_]*=\S*)*|nohup|command|exec|time|nice(?:\s+-n\s*-?\d+|\s+-\d+)?|timeout\s+\S+)\s+)*`

// The regex below still decides for a command that the reader cannot read and for inline
// code. The target rule (targetHits) tests each path word of a parsed command. The target
// rule also reads a cp or install source in the data dir as a read. MatchAllDangerousIn
// drops a regex hit that only such a source word gives.
//
// protectedOps finds a shell write to the path that follows it: a ">" or
// ">>" redirection, or tee, cp, mv, install, ln, rm, truncate, chmod, chown,
// dd, rsync, sqlite3, or sponge, or "sed -i" (also gsed and busybox sed), or
// "perl -i", or "awk -i inplace" (also gawk), or ed or ex as the first word of
// a simple command, with the path as an argument. Launcher words such as sudo,
// busybox, and env can come before ed and ex. The argument must be in the
// same simple command. The last arm is the inline code of an interpreter
// (python, perl, ruby, node, and others, with -c, -e, --eval, -r, "-", a flag
// group that ends in c or e, or a here-document) that names the path anywhere
// after it, also on a later line. The interpreter can have a folder before its
// name or another program before it, for example "uv run". A script file run
// does not match, so a skill script and a cron script do not ask.
const protectedOps = `(?:>>?\s*["']?` +
	`|\b(?:tee|cp|mv|install|ln|rm|truncate|chmod|chown|dd|rsync|sqlite3|sponge)\b[^\n;&|]*?[\s="']` +
	`|\bg?sed\s+(?:-[^\s]*i|--in-place)[^\n;&|]*?[\s"']` +
	`|\bperl\s+(?:-\S+\s+)*-[a-z]*i\S*[^\n;&|]*?[\s"']` +
	"|\\bg?awk\\b[^\\n;&|]*?-i\\s+inplace\\b[^\\n;&|]*?[\\s\"']" +
	"|(?:^|[;&|\\n(`]|\\$\\()\\s*" + launcherWords + "(?:ed|ex)\\b[^\\n;&|]*?[\\s\"']" +
	`|\b(?:python(?:[23](?:\.\d+)?)?|perl|ruby|node|deno|bun|php|lua)\s+` +
	`(?:-[xw]\s+\S+\s+|-\S+\s+)*?(?:(?:-[a-z0-9]*[ce]|-r|--eval|-)(?:\s|$|["'])|<<)[\s\S]*?` + ")"

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// ansiRe is Hermes tools/ansi_strip.py _ANSI_ESCAPE_RE: the ECMA-48 escape
// sequences and the 8-bit C1 control characters.
var ansiRe = regexp.MustCompile("\x1b(?:\\[[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]" +
	"|\\][\\s\\S]*?(?:\x07|\x1b\\\\)" +
	"|[PX^_][\\s\\S]*?(?:\x1b\\\\)" +
	"|[\x20-\x2f]+[\x30-\x7e]" +
	"|[\x30-\x7e])" +
	"|\u009b[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]" +
	"|\u009d[\\s\\S]*?(?:\x07|\u009c)" +
	"|[\u0080-\u009f]")

// invisible lists the zero-width and other invisible characters that a
// command can hide between two letters.
var invisible = map[rune]bool{
	'\u00ad': true, // soft hyphen
	'\u180e': true, // Mongolian vowel separator
	'\u200b': true, // zero-width space
	'\u200c': true, // zero-width non-joiner
	'\u200d': true, // zero-width joiner
	'\u2060': true, // word joiner
	'\u2061': true, '\u2062': true, '\u2063': true, '\u2064': true,
	'\ufeff': true, // zero-width no-break space
}

// lookalike folds Cyrillic and Greek letters that look like Latin letters,
// dash variants, and some slash and bar variants. NFKC already folds the
// fullwidth ASCII forms.
var lookalike = map[rune]rune{
	// Cyrillic, lower case
	'\u0430': 'a', '\u0432': 'b', '\u0433': 'r', '\u0435': 'e', '\u0451': 'e', '\u043a': 'k', '\u043c': 'm',
	'\u043d': 'h', '\u043e': 'o', '\u043f': 'n', '\u0440': 'p', '\u0441': 'c', '\u0442': 't', '\u0443': 'y',
	'\u0445': 'x', '\u044c': 'b', '\u0455': 's', '\u0456': 'i', '\u0457': 'i', '\u0458': 'j', '\u0501': 'd',
	'\u04bb': 'h', '\u04cf': 'l', '\u051b': 'q', '\u051d': 'w',
	// Cyrillic, upper case
	'\u0410': 'A', '\u0412': 'B', '\u0415': 'E', '\u0401': 'E', '\u041a': 'K', '\u041c': 'M', '\u041d': 'H',
	'\u041e': 'O', '\u0420': 'P', '\u0421': 'C', '\u0422': 'T', '\u0423': 'Y', '\u0425': 'X', '\u0405': 'S',
	'\u0406': 'I', '\u0408': 'J', '\u051a': 'Q', '\u051c': 'W', '\u04c0': 'I',
	// Greek, lower case
	'\u03b1': 'a', '\u03b3': 'y', '\u03b5': 'e', '\u03b9': 'i', '\u03ba': 'k', '\u03bd': 'v', '\u03bf': 'o',
	'\u03c1': 'p', '\u03c4': 't', '\u03c5': 'u', '\u03c7': 'x',
	// Greek, upper case
	'\u0391': 'A', '\u0392': 'B', '\u0395': 'E', '\u0396': 'Z', '\u0397': 'H', '\u0399': 'I', '\u039a': 'K',
	'\u039c': 'M', '\u039d': 'N', '\u039f': 'O', '\u03a1': 'P', '\u03a4': 'T', '\u03a5': 'Y', '\u03a7': 'X',
	// Latin look-alikes
	'\u0261': 'g', '\u0131': 'i',
	// Dashes and minus signs
	'\u02d7': '-', '\u2010': '-', '\u2011': '-', '\u2012': '-', '\u2013': '-',
	'\u2014': '-', '\u2015': '-', '\u2043': '-', '\u2212': '-', '\ufe58': '-',
	'\ufe63': '-', '\uff0d': '-',
	// Slashes and bars
	'\u2044': '/', '\u2215': '/', '\u29f8': '/', '\u01c0': '|', '\u2223': '|',
}

// FoldLookalikes returns s with each lookalike letter, dash, slash, and bar of
// the command gate folded to its ASCII form. It keeps the case and does not
// apply NFKC.
func FoldLookalikes(s string) string {
	return strings.Map(func(r rune) rune {
		if f, ok := lookalike[r]; ok {
			return f
		}
		return r
	}, s)
}

// NormalizeCommand prepares a command for the rules, so that hidden
// characters cannot get past them. It removes ANSI escape sequences, NUL
// bytes, and zero-width characters. It applies Unicode NFKC and folds the
// look-alike characters. It removes each backslash-newline line continuation,
// as the shell does. It collapses each run of whitespace to one space, or to
// one newline if the run has a newline, and trims the ends. NormalizeCommand
// keeps the case.
func NormalizeCommand(cmd string) string {
	s := strings.ToValidUTF8(cmd, "")
	s = ansiRe.ReplaceAllLiteralString(s, "")
	s = strings.Map(func(r rune) rune {
		if r == 0 || invisible[r] {
			return -1
		}
		return r
	}, s)
	s = norm.NFKC.String(s)
	s = FoldLookalikes(s)
	s = strings.ReplaceAll(s, "\\\r\n", "")
	s = strings.ReplaceAll(s, "\\\n", "")

	var b strings.Builder
	b.Grow(len(s))
	inSpace, newline := false, false
	for _, r := range s {
		if unicode.IsSpace(r) {
			inSpace = true
			newline = newline || r == '\n' || r == '\r'
			continue
		}
		if inSpace && b.Len() > 0 {
			if newline {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
		}
		inSpace, newline = false, false
		b.WriteRune(r)
	}
	return b.String()
}
