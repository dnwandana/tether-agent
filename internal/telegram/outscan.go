package telegram

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/security"
)

// scanFileLimit is the largest text file that the outbound scan reads.
const scanFileLimit = 1 << 20

// outScan is the outbound scan of one channel. A nil scan function scans nothing.
type outScan struct {
	// scan masks the sensitive data of a text and returns the findings (Channel.Outbound).
	scan func(sessionID string, chatID int64, text string) (string, []security.Finding)
	// private reports whether a chat stays with the owner (Channel.PrivateChat). Nil counts
	// no chat as private.
	private func(chatID int64) bool
}

// outPlan is the result of one outbound scan: the text to send, the hold flag, and the
// findings of the full answer.
type outPlan struct {
	text     string
	held     bool
	findings []security.Finding
}

// scanner builds the outbound scan from the fields of the channel at call time.
func (ch *Channel) scanner() outScan {
	return outScan{scan: ch.Outbound, private: ch.PrivateChat}
}

// active reports whether a send to chatID goes through the outbound scan.
func (o *outScan) active(chatID int64) bool {
	if o.scan == nil {
		return false
	}
	return o.private == nil || !o.private(chatID)
}

// mask returns text with each finding replaced by its label. It changes nothing when the
// scan is not active for chatID.
func (o *outScan) mask(sid string, chatID int64, text string) string {
	if !o.active(chatID) {
		return text
	}
	masked, _ := o.scan(sid, chatID, text)
	return masked
}

// files returns the paths with a finding. A text file of at most 1 MB is scanned by content,
// each other file by its base name.
func (o *outScan) files(sid string, chatID int64, files []string) []string {
	if !o.active(chatID) {
		return nil
	}
	var held []string
	for _, f := range files {
		text := filepath.Base(f)
		if b, ok := readScanText(f); ok {
			text = b
		}
		if _, found := o.scan(sid, chatID, text); len(found) > 0 {
			held = append(held, f)
		}
	}
	return held
}

// plan scans full for the findings and masks send for the text. When full and send are the
// same, one scan gives both.
func (o *outScan) plan(sid string, chatID int64, full, send string) outPlan {
	if !o.active(chatID) {
		return outPlan{text: send}
	}
	masked, found := o.scan(sid, chatID, full)
	if send != full {
		masked, _ = o.scan(sid, chatID, send)
	}
	return outPlan{text: masked, held: len(found) > 0, findings: found}
}

// readScanText returns the content of a text file: valid UTF-8, no NUL byte, at most 1 MB.
func readScanText(path string) (string, bool) {
	fh, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, scanFileLimit+1))
	if err != nil || len(b) > scanFileLimit || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", false
	}
	return string(b), true
}
