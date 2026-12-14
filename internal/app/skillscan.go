package app

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dnwandana/tether-agent/internal/gateway"
	"github.com/dnwandana/tether-agent/internal/skills"
	"github.com/dnwandana/tether-agent/internal/telegram"
)

// skillScanEvery is the shortest time between two scans of the local skills.
const skillScanEvery = 5 * time.Minute

// skillDangerKeyPrefix starts the kv key of a skill result that the owner got. The key is the
// prefix and the slash path of the skill folder. The value is the content hash.
const skillDangerKeyPrefix = "skill_danger:"

// skillScanNoticeMax is the most skills that one notice lists, so the notice stays one message.
const skillScanNoticeMax = 20

// skillScanTick starts a scan of the local skills in a goroutine. It does nothing when
// skills.guard is false, when the throttle is not due, or after Close. A cold scan then does
// not delay the due cron jobs, and two ticks do not run two scans. The scan does not end with
// the tick: its context ends at Close.
func (a *App) skillScanTick(_ context.Context, th *throttle) {
	if !a.Cfg.Skills.Guard {
		return
	}
	a.skillScanMu.Lock()
	defer a.skillScanMu.Unlock()
	if a.skillScanStopped || !th.start(a.now()) {
		return
	}
	// The throttle runs one scan at a time, so the context of the last scan is free now.
	if a.skillScanCancel != nil {
		a.skillScanCancel()
	}
	var scanCtx context.Context
	scanCtx, a.skillScanCancel = context.WithCancel(context.Background())
	a.skillScans.Go(func() {
		defer th.done()
		a.scanSkills(scanCtx)
	})
}

// stopSkillScans stops new scans, ends the context of a running scan, and waits for it.
func (a *App) stopSkillScans() {
	a.skillScanMu.Lock()
	a.skillScanStopped = true
	if a.skillScanCancel != nil {
		a.skillScanCancel()
	}
	a.skillScanMu.Unlock()
	a.skillScans.Wait()
}

// scanSkills sends one message to the owner for all dangerous skills that are new. A skill is
// new when the stored hash of its content differs. A key is set only after a send that worked,
// or when no owner chat exists, because then no chat can get the message.
func (a *App) scanSkills(ctx context.Context) {
	dangers, _, err := skills.DangerousLocal(filepath.Join(a.DataDir, "skills"))
	if err != nil {
		a.Log.Warn("skills: cannot scan the local skills", "err", err.Error())
		return
	}
	var fresh []skills.Danger
	for _, d := range dangers {
		if v, ok, err := a.DB.KVGet(ctx, skillDangerKeyPrefix+d.Path); err == nil && ok && v == d.Hash {
			continue
		}
		fresh = append(fresh, d)
	}
	if len(fresh) == 0 {
		return
	}
	err = a.sendOwnerText(ctx, skillNoticeText(fresh))
	switch {
	case err == nil:
	case errors.Is(err, telegram.ErrNoOwnerChat):
		a.Log.Warn("skills: no owner chat for the skill notice; tether doctor lists the skills", "count", len(fresh))
	default:
		a.Log.Warn("skills: cannot send the skill notice", "err", err.Error())
		return
	}
	for _, d := range fresh {
		if err := a.DB.KVSet(ctx, skillDangerKeyPrefix+d.Path, d.Hash); err != nil {
			a.Log.Warn("skills: cannot store the skill notice key", "key", skillDangerKeyPrefix+d.Path, "err", err.Error())
		}
	}
}

// skillNoticeText returns the Markdown text of the skill notice. It escapes each user value.
// It lists at most skillScanNoticeMax skills and gives the count of the others.
func skillNoticeText(ds []skills.Danger) string {
	lines := make([]string, 0, min(len(ds), skillScanNoticeMax)+1)
	for _, d := range ds[:min(len(ds), skillScanNoticeMax)] {
		lines = append(lines, "• "+gateway.EscapeMarkdown(d.Name)+" (skills/"+gateway.EscapeMarkdown(d.Path)+"): "+gateway.EscapeMarkdown(d.Rule))
	}
	if more := len(ds) - skillScanNoticeMax; more > 0 {
		lines = append(lines, "• and "+strconv.Itoa(more)+" more")
	}
	return "⚠️ **Skill guard**" + "\n" +
		"These skills have content that the guard rates dangerous, with no owner override. The agent can still load them:" + "\n" +
		strings.Join(lines, "\n") + "\n\n" +
		"Read the files, or remove the skill. tether doctor lists them too."
}
