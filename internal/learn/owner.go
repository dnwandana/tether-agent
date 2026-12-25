package learn

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/textmatch"
)

// OwnerTexts finds the words that the owner typed, to check a quote.
type OwnerTexts struct {
	db      *db.DB
	isOwner func(string) bool
	clean   func(string) string
}

// NewOwnerTexts returns an OwnerTexts. isOwner tells if a user id is an owner. clean removes
// the framing blocks from a user message. Each of them may be nil.
func NewOwnerTexts(d *db.DB, isOwner func(userID string) bool, clean func(text string) string) *OwnerTexts {
	return &OwnerTexts{db: d, isOwner: isOwner, clean: clean}
}

// ownerMessageCond and ownerRowCond skip the rows of a member. A member can talk in a shared session that an
// owner opened, so the user_id of the session does not tell who sent a row.
const (
	ownerMessageCond = ` AND m.role = 'user' AND m.observed = 0 AND m.member = 0`
	ownerRowCond     = ownerMessageCond + ` AND s.kind = 'chat'`
)

type ownerRow struct{ content, source, userID string }

// HasQuote reports whether quote (3 or more words) is inside an owner message. With a session
// id, it reads that session, or the chat parent of a review session. With an empty id, it
// reads all owner sessions through the full-text index. A shared session has an empty user_id,
// so its member texts never count. A row that a member sent never counts.
func (o *OwnerTexts) HasQuote(ctx context.Context, sessionID, quote string) (bool, error) {
	q := textmatch.Normalize(quote)
	if len(strings.Fields(q)) < 3 {
		return false, nil
	}
	var rows []ownerRow
	var err error
	if sessionID != "" {
		id, found, err := o.chatParent(ctx, sessionID)
		if err != nil || !found {
			return false, err
		}
		rows, err = o.read(ctx, `SELECT m.content, s.source, s.user_id FROM messages m JOIN sessions s ON s.id = m.session_id WHERE m.session_id = ?`+ownerRowCond, id)
		if err != nil {
			return false, err
		}
	} else {
		rows, err = o.read(ctx, `SELECT m.content, s.source, s.user_id FROM messages_fts JOIN messages m ON m.id = messages_fts.rowid JOIN sessions s ON s.id = m.session_id WHERE messages_fts MATCH ?`+ownerRowCond+` ORDER BY m.id DESC LIMIT 500`, `"`+q+`"`)
		if err != nil {
			return false, err
		}
	}
	for _, r := range rows {
		if !o.SentByOwner(r.source, r.userID) {
			continue
		}
		text := r.content
		if o.clean != nil {
			text = o.clean(text)
		}
		if textmatch.ContainsOnWords(textmatch.Normalize(text), q) {
			return true, nil
		}
	}
	return false, nil
}

// SentByOwner reports whether the user rows of a session with this source and user id can come
// from an owner. It can query the database, so the caller keeps no rows open.
func (o *OwnerTexts) SentByOwner(source, userID string) bool {
	return source == "cli" || source == "dashboard" ||
		(userID != "" && o.isOwner != nil && o.isOwner(userID))
}

const (
	ownerWordsMax     = 10   // the entries that Words keeps
	ownerWordsPage    = 30   // the rows that one query of Words reads
	ownerWordMaxChars = 2000 // the characters that one entry keeps
	skillCommandMark  = `[IMPORTANT: The user has invoked the "`
	skillArgsMark     = "\n\nThe user has provided the following instruction alongside the skill invocation: "
	skillDirMark      = "\n\n[Skill directory: "                 // after the skill body
	skillFilesEndMark = "\n\nLoad any of these with skill_view(" // after the file names of the skill
	goalSetMark       = "[Goal set]"
)

// nowPrefixRe matches the date prefix that the agent puts in front of a user message on a
// later day.
var nowPrefixRe = regexp.MustCompile(`^\[now: \d{4}-\d{2}-\d{2} \d{2}:\d{2} [+-]\d{2}\] `)

// ownerRowBody returns the stored text without the date prefix and without the restore note
// of /rollback, which the agent puts in front of a user message in this order.
func ownerRowBody(content string) string {
	content = nowPrefixRe.ReplaceAllString(content, "")
	if strings.HasPrefix(content, "[System note: ") {
		if _, rest, ok := strings.Cut(content, "]\n\n"); ok {
			return rest
		}
	}
	return content
}

// skillCommandText returns the owner words of a skill command: the start of the skill, and the
// text that the owner typed after the command. ok is false when body does not start with the
// mark of a skill command.
func (o *OwnerTexts) skillCommandText(body string) (text string, ok bool) {
	rest, ok := strings.CutPrefix(body, skillCommandMark)
	if !ok {
		return "", false
	}
	name, _, _ := strings.Cut(rest, `"`)
	text = "The owner started the skill " + name + "."
	if args := o.cleaned(skillCommandArgs(rest)); args != "" {
		text += "\n" + args
	}
	return text, true
}

// skillCommandArgs returns the text after the arguments mark. The skill body, a file name of
// the skill, and a document in the arguments can hold the same marks. The owner did not type
// these texts, so an unclear place of the mark gives "".
func skillCommandArgs(text string) string {
	_, tail, ok := strings.Cut(text, skillDirMark)
	if !ok || strings.Contains(tail, skillDirMark) {
		return ""
	}
	_, args, ok := strings.Cut(tail, skillArgsMark)
	if !ok || strings.Contains(args, skillArgsMark) || strings.Contains(args, skillFilesEndMark) {
		return ""
	}
	return args
}

// cleaned returns text without the framing blocks and the outer spaces.
func (o *OwnerTexts) cleaned(text string) string {
	if o.clean != nil {
		text = o.clean(text)
	}
	return strings.TrimSpace(text)
}

// Words returns the last words that the owner typed in the root session, oldest first, and
// the id of the newest row that gave an entry. A session that is not of the kind chat gives
// no words.
func (o *OwnerTexts) Words(ctx context.Context, rootSessionID string) (words []string, newest int64, err error) {
	// All rows of a session have one source and one user id, so one owner test is enough. It
	// can query the same database, which has one connection, so it runs with no open rows.
	var source, userID string
	err = o.db.QueryRowContext(ctx, `SELECT COALESCE(source, ''), COALESCE(user_id, '') FROM sessions WHERE id = ? AND kind = 'chat'`,
		rootSessionID).Scan(&source, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if !o.SentByOwner(source, userID) {
		return nil, 0, nil
	}
	var goal string
	goalRead := false
	// Many rows can give no entry, for example the turns of a goal. So Words reads pages until
	// it has all entries.
	for before := int64(math.MaxInt64); len(words) < ownerWordsMax; {
		page, err := o.wordRows(ctx, rootSessionID, before)
		if err != nil {
			return nil, 0, err
		}
		for _, r := range page {
			body := ownerRowBody(r.content)
			text, ok := o.skillCommandText(body)
			switch {
			case ok:
			case strings.HasPrefix(body, goalSetMark):
				if !goalRead {
					if goal, err = o.goalText(ctx, rootSessionID); err != nil {
						return nil, 0, err
					}
					goalRead = true
				}
				text = strings.TrimSpace(goal)
			default:
				text = o.cleaned(r.content)
			}
			if text == "" {
				continue
			}
			if len(words) == 0 {
				newest = r.id
			}
			if r := []rune(text); len(r) > ownerWordMaxChars {
				text = string(r[:ownerWordMaxChars])
			}
			words = append(words, text)
			if len(words) == ownerWordsMax {
				break
			}
		}
		if len(page) < ownerWordsPage {
			break
		}
		before = page[len(page)-1].id
	}
	slices.Reverse(words)
	return words, newest, nil
}

type wordRow struct {
	id      int64
	content string
}

// wordRows returns one page of the user rows of the session with an id below before, newest
// first. It closes the rows before it returns.
func (o *OwnerTexts) wordRows(ctx context.Context, sessionID string, before int64) ([]wordRow, error) {
	rs, err := o.db.QueryContext(ctx, `SELECT m.id, m.content FROM messages m WHERE m.session_id = ? AND m.id < ?`+
		ownerMessageCond+` ORDER BY m.id DESC LIMIT ?`, sessionID, before, ownerWordsPage)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []wordRow
	for rs.Next() {
		var r wordRow
		if err := rs.Scan(&r.id, &r.content); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

// goalText returns the goal of the session, or "" when it has none.
func (o *OwnerTexts) goalText(ctx context.Context, sessionID string) (string, error) {
	var state string
	err := o.db.QueryRowContext(ctx, `SELECT state FROM goals WHERE session_id = ?`, sessionID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var g struct {
		Goal string `json:"goal"`
	}
	if json.Unmarshal([]byte(state), &g) != nil {
		return "", nil // a broken goal row gives no words
	}
	return g.Goal, nil
}

// chatParent follows parent_id from the session to the first session of kind chat.
func (o *OwnerTexts) chatParent(ctx context.Context, id string) (string, bool, error) {
	for range 8 {
		var kind string
		var parent *string
		rs, err := o.db.QueryContext(ctx, `SELECT kind, parent_id FROM sessions WHERE id = ?`, id)
		if err != nil {
			return "", false, err
		}
		found := false
		if rs.Next() {
			found = true
			if err := rs.Scan(&kind, &parent); err != nil {
				rs.Close()
				return "", false, err
			}
		}
		if err := rs.Err(); err != nil {
			rs.Close()
			return "", false, err
		}
		rs.Close()
		if !found {
			return "", false, nil
		}
		if kind == "chat" {
			return id, true, nil
		}
		if parent == nil || *parent == "" {
			return "", false, nil
		}
		id = *parent
	}
	return "", false, nil
}

// read runs the query and closes the rows before it returns.
func (o *OwnerTexts) read(ctx context.Context, query string, args ...any) ([]ownerRow, error) {
	rs, err := o.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []ownerRow
	for rs.Next() {
		var r ownerRow
		var src, uid *string
		if err := rs.Scan(&r.content, &src, &uid); err != nil {
			return nil, err
		}
		if src != nil {
			r.source = *src
		}
		if uid != nil {
			r.userID = *uid
		}
		out = append(out, r)
	}
	return out, rs.Err()
}
