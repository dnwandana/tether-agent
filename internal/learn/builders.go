package learn

import (
	"context"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/db"
	"github.com/dnwandana/tether-agent/internal/skills"
)

// NewSkillManager returns the skill manager of the folder dir. It records each copy in the
// skill log of d. The config must be complete, because the manager adds no default.
func NewSkillManager(cfg config.SkillsConfig, dir string, d *db.DB) *skills.Manager {
	return &skills.Manager{Dir: dir, Guard: cfg.Guard, SkillMDMaxChars: cfg.SkillMDMaxChars,
		SupportFileMaxBytes: cfg.SupportFileMaxBytes, Copies: NewSkillLog(d), HistoryKeep: cfg.HistoryKeep}
}

// NewCurator returns the skill curator of the folder dir. The config must be complete,
// because the curator adds no default. cronUsers names the cron jobs that use a skill.
func NewCurator(cfg config.SkillsConfig, dir string, store skills.CuratorStore, now func() time.Time,
	cronUsers func(ctx context.Context, names []string) (map[string][]string, error)) *skills.Curator {
	return &skills.Curator{Dir: dir, External: cfg.ExternalDirs, Store: store, CronUsers: cronUsers,
		Cfg: cfg.Curator, Now: now}
}
