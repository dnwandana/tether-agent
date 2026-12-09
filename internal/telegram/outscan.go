package telegram

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/security"
)

// scanFileLimit is the block size of the content scan.
const scanFileLimit = 1 << 20

// scanReadLimit is the most bytes that the content scan reads from one file. Telegram
// refuses a larger upload, so the send of such a file fails and its tail needs no scan.
// The limit also keeps a very large file from holding the send. A test sets a small value.
var scanReadLimit int64 = maxUploadBytes

// scanOverlap is the end of a block that the next block reads again, so a finding at the
// end of a block is found. scanHeadBytes is the head of a file that tells if it is text.
const (
	scanOverlap   = 4 << 10
	scanHeadBytes = 8 << 10
)

// scanTextExt holds the extensions of the files that the outbound scan reads as text.
var scanTextExt = map[string]bool{
	".txt": true, ".md": true, ".log": true, ".csv": true, ".tsv": true, ".json": true,
	".jsonl": true, ".yaml": true, ".yml": true, ".toml": true, ".ini": true, ".conf": true,
	".cfg": true, ".env": true, ".xml": true, ".html": true, ".sql": true, ".py": true,
	".sh": true, ".js": true, ".ts": true, ".go": true,
}

// outScan is the outbound scan of one channel. A nil scan function scans nothing.
type outScan struct {
	// scan masks the sensitive data of a text and returns the findings (Channel.Outbound).
	scan func(sessionID string, chatID int64, text string) (string, []security.Finding)
	// private reports whether a chat stays with the owner (Channel.PrivateChat). Nil counts
	// no chat as private.
	private func(chatID int64) bool
	// log gets one warning for a file that the scan cannot read. Nil writes no line.
	log *slog.Logger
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
	return outScan{scan: ch.Outbound, private: ch.PrivateChat, log: ch.logger()}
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

// files returns the paths with a finding. It scans the base name of each file and the
// content of each text-like file, up to scanReadLimit bytes.
func (o *outScan) files(sid string, chatID int64, files []string) []string {
	if !o.active(chatID) {
		return nil
	}
	var held []string
	for _, f := range files {
		if _, found := o.scan(sid, chatID, filepath.Base(f)); len(found) > 0 {
			held = append(held, f)
			continue
		}
		if o.contentFinding(sid, chatID, f) {
			held = append(held, f)
		}
	}
	return held
}

// contentFinding reports whether the first scanReadLimit bytes of a text-like file have a
// finding. A read error gives false and one warning.
func (o *outScan) contentFinding(sid string, chatID int64, path string) bool {
	fh, err := os.Open(path)
	if err != nil {
		o.warn(path, err)
		return false
	}
	defer fh.Close()
	head := make([]byte, scanHeadBytes)
	n, err := io.ReadFull(fh, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		o.warn(path, err)
		return false
	}
	head = head[:n]
	if !textLike(filepath.Base(path), head) {
		return false
	}
	found := false
	err = eachScanBlock(io.MultiReader(bytes.NewReader(head), io.LimitReader(fh, scanReadLimit-int64(len(head)))), func(text string) bool {
		_, f := o.scan(sid, chatID, text)
		found = len(f) > 0
		return found
	})
	if err != nil {
		o.warn(path, err)
	}
	return found
}

// warn writes one warning for a file that the scan cannot read.
func (o *outScan) warn(path string, err error) {
	if o.log != nil {
		o.log.Warn("outbound scan cannot read the file", "path", path, "err", err)
	}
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

// textLike reports whether the outbound scan reads the content of the file: a text
// extension, a name that starts with ".env", or a head that is valid UTF-8 with no NUL byte.
func textLike(name string, head []byte) bool {
	if scanTextExt[strings.ToLower(filepath.Ext(name))] || strings.HasPrefix(name, ".env") {
		return true
	}
	if len(head) >= scanHeadBytes {
		// The cut can be inside a rune. Remove an incomplete rune from the end.
		for i := 1; i <= 3 && i <= len(head); i++ {
			if utf8.RuneStart(head[len(head)-i]) {
				if !utf8.FullRune(head[len(head)-i:]) {
					head = head[:len(head)-i]
				}
				break
			}
		}
	}
	return utf8.Valid(head) && bytes.IndexByte(head, 0) < 0
}

// scanText returns the block as text for the scan: with no NUL byte, and with each
// invalid byte replaced.
func scanText(block []byte) string {
	if bytes.IndexByte(block, 0) >= 0 {
		block = bytes.ReplaceAll(block, []byte{0}, nil)
	}
	return strings.ToValidUTF8(string(block), "\uFFFD")
}

// eachScanBlock reads r to its end in blocks of scanFileLimit bytes and calls fn with the
// text of each block. Each block after the first starts with the last scanOverlap bytes of
// the block before it. It stops when fn returns true.
func eachScanBlock(r io.Reader, fn func(text string) (stop bool)) error {
	buf := make([]byte, scanFileLimit)
	keep := 0
	for {
		n, err := io.ReadFull(r, buf[keep:])
		if n > 0 && fn(scanText(buf[:keep+n])) {
			return nil
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
		keep = copy(buf, buf[len(buf)-scanOverlap:])
	}
}
