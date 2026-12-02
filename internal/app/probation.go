package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/dnwandana/tether-agent/internal/update"
)

// probationWindow is the run time after which a gateway of the new release ends the
// probation of an update. A crash at start comes in seconds.
var probationWindow = 120 * time.Second

// processStart is the start of the process. The probation time counts from it, so a long
// getMe outage at start ends the probation and keeps the new release. Tests change it.
var processStart = time.Now()

// rollbackNoticeText is the home chat notice after the start script of the unit put the
// old binary back. The arguments are from, to, to, and to.
const rollbackNoticeText = "⚠️ Tether rolled back to %s. Version %s failed 3 starts. tether update skips %s now. Run tether update --tag %s to try it again."

// StartProbation ends the probation of an update when this gateway runs the new release:
// at the first answered turn, or when the process has run for probationWindow. It sets
// Deps.TurnAnswered of the gateway, so call it before the channels start. A gateway of
// another version ends nothing, because update.EndProbation compares the versions.
func (a *App) StartProbation(ctx context.Context, version string) {
	var once sync.Once
	end := func() { once.Do(func() { a.EndProbation(version) }) }
	a.Gateway().Deps.TurnAnswered = end
	left := probationWindow - time.Since(processStart)
	if left <= 0 {
		end()
		return
	}
	go func() {
		timer := time.NewTimer(left)
		defer timer.Stop()
		select {
		case <-timer.C:
			end()
		case <-ctx.Done():
		}
	}()
}

// EndProbation removes probation.json and probation.count when version is the new release
// of the probation. It always removes probation.swap. runGateway also calls it after a clean
// stop. An error is logged.
func (a *App) EndProbation(version string) {
	ended, err := update.EndProbation(a.DataDir, version)
	if err != nil {
		a.Log.Warn("update: cannot end the probation", "version", version, "err", err.Error())
	}
	if ended {
		a.Log.Info("update: the probation of this release ended", "version", version)
	}
}

// rollbackNotice takes the rollback record of the start script. It adds the failed version
// to the skip list and returns the notice text. ok is false when no valid record exists.
func (a *App) rollbackNotice() (text string, ok bool) {
	p, ok, err := update.TakeRolledBack(a.DataDir)
	if err != nil {
		a.Log.Warn("update: cannot read the rollback record", "err", err.Error())
		return "", false
	}
	if !ok {
		return "", false
	}
	if err := update.AddSkipped(a.DataDir, p.To); err != nil {
		a.Log.Warn("update: cannot add the failed version to the skip list", "version", p.To, "err", err.Error())
	}
	a.Log.Warn("update: the start script rolled back the binary", "from", p.From, "to", p.To)
	return fmt.Sprintf(rollbackNoticeText, p.From, p.To, p.To, p.To), true
}
