package app

import "github.com/dnwandana/tether-agent/internal/gateway"

// cronRefusedNote returns the first line of a cron output that comes to the owner, because
// telegram.allowed_chats does not hold the origin group of the job. The text is Markdown, so
// the job name and the group title are escaped.
func cronRefusedNote(name, title string) string {
	return "⚠️ The job **" + gateway.EscapeMarkdown(name) + "** sends to the group " + gateway.EscapeMarkdown(title) +
		", which is not in telegram.allowed_chats, so this output comes to you. Add the group to " +
		"telegram.allowed_chats and restart, or change the target of the job on the dashboard. " +
		"To stop the job, delete it with /jobs."
}

// heldRefusedText returns the text of cron.HeldRefused for a held row whose group is not in
// telegram.allowed_chats. The held card and the dashboard show plain text, so the title is not
// escaped. cron.ResolveHeld adds the final period and "Drop it.".
func heldRefusedText(title string) string {
	return "the group " + title + " is not in telegram.allowed_chats"
}
