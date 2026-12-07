package gateway

import (
	"context"

	"github.com/dnwandana/tether-agent/internal/agent"
)

// sendCard sends a change line or a change card of a turn. A line has no buttons and goes
// out with no sound. A card with a notices row gets buttons. In a Telegram group that has a
// member, the line or the card goes to the private chat of the owner, and no notice text
// goes to the group. A send with no AckReply, or a card of a turn with no user, gets the
// commands as lines, because no button can bind to a user there.
func (g *Gateway) sendCard(ctx context.Context, in Inbound, r Renderer, user string, n agent.Notice) {
	l := g.Deps.Learn
	group := in.Source == "telegram" && l != nil && l.GroupHasMember != nil && l.SendPrivate != nil &&
		l.GroupHasMember(ctx, in.Key)
	if n.Line {
		if group {
			g.sendPrivate(ctx, in.Key, Reply{Text: n.Text, Silent: true})
			return
		}
		ackLine(r, n.Text)
		return
	}
	rr, isReply := r.(ReplyRenderer)
	interactive := group || isReply && user != ""
	if rep, ok := cardFor(ctx, *g.Deps, n, interactive); ok {
		switch {
		case group:
			if g.sendPrivate(ctx, in.Key, rep) {
				r.Ack("Sent to your private chat.")
			}
		case isReply && user != "":
			rr.AckReply(rep)
		default:
			r.Ack(rep.Text)
		}
		return
	}
	// A card with no row, or with a row that cannot be read, has no buttons.
	if group {
		g.sendPrivate(ctx, in.Key, Reply{Text: n.Text})
		return
	}
	r.Ack(n.Text)
}

// sendPrivate sends rep to the private chat of the owner. It logs a failed send with the
// session key and reports whether the send worked.
func (g *Gateway) sendPrivate(ctx context.Context, key string, rep Reply) bool {
	if err := g.Deps.Learn.SendPrivate(ctx, key, rep); err != nil {
		g.logger().Error("gateway: cannot send a notice to the private chat", "key", key, "err", err.Error())
		return false
	}
	return true
}

// ackLine sends a change line with no sound and no buttons.
func ackLine(r Renderer, text string) {
	if rr, ok := r.(ReplyRenderer); ok {
		rr.AckReply(Reply{Text: text, Silent: true})
		return
	}
	if sa, ok := r.(SilentAcker); ok {
		sa.AckSilent(text)
		return
	}
	r.Ack(text)
}

// cardFor builds the reply of a change card from its notices row. interactive selects
// buttons, and false selects command lines. ok is false for a card with no row or with a
// row that cannot be read.
func cardFor(ctx context.Context, d Deps, n agent.Notice, interactive bool) (Reply, bool) {
	if n.ID == 0 || d.Learn == nil || d.Learn.Notices == nil {
		return Reply{}, false
	}
	row, err := d.Learn.Notices.Get(ctx, n.ID)
	if err != nil {
		if d.Log != nil {
			d.Log.Error("gateway: cannot read the notice of a card", "notice", n.ID, "err", err.Error())
		}
		return Reply{}, false
	}
	return CardReply(row, interactive), true
}
