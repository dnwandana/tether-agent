package security

// CleanPreview returns text as one line of safe preview text, with at most limit runes and never
// more than 200. It removes control and format runes, secrets, and card, IBAN, and phone numbers,
// and it masks the digits before a cut. When isCommand is true, a password change keeps only its
// program word. The audit rows of execute_code use it.
func CleanPreview(red *Redactor, text string, isCommand bool, limit int) string {
	limit = min(max(limit, 1), maxSummaryRunes)
	if isCommand {
		// Read the full text: the cut can drop the program word.
		if w := programWord(text); w != "" {
			return w
		}
	}
	// Redact the full clean line before the cut. A cut can split a secret, and then the
	// redaction cannot find it. A control rune can also hide a secret, so remove them first.
	s := cutRunes(red.Redact(cleanLine(text)), maxSummaryRunes)
	s = maskCutDigits(RedactFindings(s, Scan(s, nil, nil)))
	return cutRunes(s, limit)
}
