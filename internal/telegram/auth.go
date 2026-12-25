package telegram

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/sessions"
)

// AuthAction is the result of Authorize.
type AuthAction string

// The authorization results.
const (
	AuthAllow  AuthAction = "allow"  // answer the message
	AuthIgnore AuthAction = "ignore" // drop the message with no reply
	AuthPair   AuthAction = "pair"   // reply with a pairing code (DM only)
)

// Authorize decides if the sender of a message may use the bot (Hermes
// _is_user_authorized). The checks run in this order:
//
//  1. group_allowed_chats for a group message ("*" allows each group)
//  2. allow_all_users
//  3. allowed_users, and group_allowed_users in a group
//  4. the users that pairing approved
//
// With no allowlist and allow_all_users off, nobody is allowed. An unknown
// group sender is ignored. An unknown DM sender gets unauthorized_dm_behavior.
// When that is empty, the default is "ignore" if any allowlist is set, else
// "pair". isPairApproved can be nil.
func Authorize(cfg config.TelegramConfig, n Normalized, isPairApproved func(userID string) bool) AuthAction {
	if authorized(cfg, n, isPairApproved) {
		return AuthAllow
	}
	if n.Kind != KindDM {
		return AuthIgnore
	}
	switch cfg.UnauthorizedDMBehavior {
	case "pair":
		return AuthPair
	case "":
		if anyAllowlist(cfg) {
			return AuthIgnore
		}
		return AuthPair
	default:
		return AuthIgnore
	}
}

func authorized(cfg config.TelegramConfig, n Normalized, isPairApproved func(string) bool) bool {
	isGroup := n.Kind == KindGroup
	// The chat allowlist also applies to a message with no sender id, for
	// example an anonymous admin post.
	if isGroup && n.ChatID != "" {
		chats := trimmed(cfg.GroupAllowedChats)
		if slices.Contains(chats, "*") || slices.Contains(chats, n.ChatID) {
			return true
		}
	}
	return IsOwner(cfg, n, isPairApproved)
}

// IsOwner reports whether the sender of n is an owner. An owner is a sender that the
// allowlists admit by user ID: allow_all_users, pairing, allowed_users, and
// group_allowed_users in a group. A sender that only group_allowed_chats admits is a
// member. A message with no user ID is never from an owner. isPairApproved can be nil.
//
// Authorize and the owner check use it, so the two stay the same. It checks the lists before
// the pairing query, because the query reads state.db.
func IsOwner(cfg config.TelegramConfig, n Normalized, isPairApproved func(userID string) bool) bool {
	if n.UserID == "" {
		return false
	}
	if cfg.AllowAllUsers {
		return true
	}
	// group_allowed_users applies only in groups. It does not open DMs.
	ids := trimmed(cfg.AllowedUsers)
	if n.Kind == KindGroup {
		ids = append(ids, trimmed(cfg.GroupAllowedUsers)...)
	}
	if slices.Contains(ids, "*") || slices.Contains(ids, n.UserID) {
		return true
	}
	return isPairApproved != nil && isPairApproved(n.UserID)
}

// OwnerChat returns the private chat of the owner for a turn of userID: the chat of userID when
// IsOwnerPrivateChat accepts it, else HomeOwnerChat. ok is false when no owner chat exists.
// "*" and allow_all_users do not make an owner here, because the owner chat gets the original
// of a masked answer and the secret cards.
func (ch *Channel) OwnerChat(ctx context.Context, userID string) (chatID int64, ok bool) {
	if id, err := strconv.ParseInt(userID, 10, 64); err == nil && ch.IsOwnerPrivateChat(ctx, id) {
		return id, true
	}
	return ch.HomeOwnerChat(ctx)
}

// HomeOwnerChat returns the private chat of the owner for a send with no user: the home
// channel when IsOwnerPrivateChat accepts it, else the first numeric allowed_users entry,
// else the first approved paired user.
func (ch *Channel) HomeOwnerChat(ctx context.Context) (chatID int64, ok bool) {
	chatID, err := ch.homeOwnerChat(ctx)
	return chatID, err == nil
}

// homeOwnerChat is HomeOwnerChat with an error. The error is ErrNoOwnerChat only when no owner
// chat exists. After a failed read of the paired users, it is the read error, so the caller can
// try again.
func (ch *Channel) homeOwnerChat(ctx context.Context) (int64, error) {
	if home, found := HomeTarget(ctx, ch.DB, ch.Cfg, false); found {
		if id, err := strconv.ParseInt(home.ChatID, 10, 64); err == nil && ch.IsOwnerPrivateChat(ctx, id) {
			return id, nil
		}
	}
	for _, s := range trimmed(ch.Cfg.AllowedUsers) {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil && id > 0 {
			return id, nil
		}
	}
	ids, err := ch.pairedUserIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("telegram: find the owner chat: %w", err)
	}
	if len(ids) == 0 {
		return 0, ErrNoOwnerChat
	}
	return ids[0], nil
}

// IsOwnerPrivateChat reports whether chatID is a private chat of an owner: a positive id that is
// a numeric allowed_users entry or an approved paired user. allow_all_users and "*" do not count.
func (ch *Channel) IsOwnerPrivateChat(ctx context.Context, chatID int64) bool {
	if chatID <= 0 {
		return false
	}
	want := strconv.FormatInt(chatID, 10)
	if slices.Contains(trimmed(ch.Cfg.AllowedUsers), want) {
		return true
	}
	return ch.Pair != nil && ch.Pair.IsApproved(ctx, "telegram", want)
}

// pairedUserIDs returns the numeric ids of the approved paired users, in the order of
// Pairing.List. A failed list gives no ids. The log gets its error, but not after a stop.
func (ch *Channel) pairedUserIDs(ctx context.Context) ([]int64, error) {
	if ch.Pair == nil {
		return nil, nil
	}
	rows, err := ch.Pair.List(ctx, "telegram")
	if err != nil {
		if ctx.Err() == nil {
			ch.logger().Warn("owner chat: cannot list the paired users", "err", err)
		}
		return nil, err
	}
	var ids []int64
	for _, r := range rows {
		if r.Status != PairApproved {
			continue
		}
		if id, err := strconv.ParseInt(r.UserID, 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// OwnerOf returns a function that gives the owner flag and the shared flag of a session
// that has no sender. It rebuilds the session key from the session row and the current
// config, and it does not parse the key. A key that the config does not rebuild, a shared
// group or topic, and an observed chat fail closed: not owner, shared. A DM, a CLI session,
// and a cron session are owner, not shared. isPairApproved can be nil.
func OwnerOf(cfg config.TelegramConfig, isPairApproved func(userID string) bool) func(sess *sessions.Session) (owner, shared bool) {
	return func(sess *sessions.Session) (owner, shared bool) {
		if sess == nil || sess.Source != "telegram" {
			return true, false
		}
		if sess.Key == SessionKey("dm", sess.ChatID, sess.ThreadID, "", false, false) {
			return true, false
		}
		observed := cfg.ObserveUnmentionedGroupMessages && observeAllowed(cfg, sess.ChatID)
		if sess.UserID != "" && !observed &&
			!IsSharedKey("group", sess.ThreadID, sess.UserID, cfg.GroupSessionsPerUser, cfg.ThreadSessionsPerUser) &&
			sess.Key == SessionKey("group", sess.ChatID, sess.ThreadID, sess.UserID, cfg.GroupSessionsPerUser, cfg.ThreadSessionsPerUser) {
			n := Normalized{Kind: KindGroup, ChatID: sess.ChatID, UserID: sess.UserID}
			return IsOwner(cfg, n, isPairApproved), false
		}
		return false, true
	}
}

// sender holds the checks of the sender of one update. Each check runs at most one time, and
// only when a caller asks for it, because the pairing query reads state.db. The mutex is
// necessary because an album flush runs in another goroutine.
type sender struct {
	cfg     config.TelegramConfig
	n       Normalized
	pair    func(userID string) bool
	ownerFn func() bool // replaces the owner check when set, for example from a tap

	mu                  sync.Mutex
	authDone, ownerDone bool
	authVal             AuthAction
	ownerVal            bool
}

// newSender builds the sender of n. No check runs until the first call.
func (ch *Channel) newSender(ctx context.Context, n Normalized) *sender {
	return &sender{cfg: ch.Cfg, n: n, pair: ch.pairApproved(ctx)}
}

// auth returns the result of Authorize for the sender. It runs the check one time.
func (s *sender) auth() AuthAction {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.authDone {
		s.authDone = true
		s.authVal = Authorize(s.cfg, s.n, s.pair)
	}
	return s.authVal
}

// owner reports whether the sender is an owner. It runs the check one time.
func (s *sender) owner() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ownerDone {
		s.ownerDone = true
		if s.ownerFn != nil {
			s.ownerVal = s.ownerFn()
		} else {
			s.ownerVal = IsOwner(s.cfg, s.n, s.pair)
		}
	}
	return s.ownerVal
}

// anyAllowlist reports whether the config restricts access with a list.
func anyAllowlist(cfg config.TelegramConfig) bool {
	return len(trimmed(cfg.AllowedUsers)) > 0 ||
		len(trimmed(cfg.GroupAllowedUsers)) > 0 ||
		len(trimmed(cfg.GroupAllowedChats)) > 0
}
