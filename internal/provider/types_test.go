package provider

import "testing"

func TestUsagePromptTokens(t *testing.T) {
	// The 1-hour writes are a part of the writes, so PromptTokens does not add them again.
	u := Usage{InputTokens: 10, OutputTokens: 7, CacheReadTokens: 20, CacheWriteTokens: 30, CacheWrite1hTokens: 30}
	eq(t, u.PromptTokens(), 60)
	eq(t, Usage{}.PromptTokens(), 0)
}
