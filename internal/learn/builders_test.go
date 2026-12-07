package learn

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/dbtest"
)

func TestNewSkillManager(t *testing.T) {
	d := dbtest.Open(t)
	cfg := config.Default().Skills
	m := NewSkillManager(cfg, "/data/skills", d)
	if m.Dir != "/data/skills" || m.Guard != cfg.Guard || m.SkillMDMaxChars != cfg.SkillMDMaxChars ||
		m.SupportFileMaxBytes != cfg.SupportFileMaxBytes || m.HistoryKeep != cfg.HistoryKeep || m.Copies == nil {
		t.Fatalf("%+v", m)
	}
}

func TestNewCurator(t *testing.T) {
	cfg := config.Default().Skills
	cfg.ExternalDirs = []string{"/ext"}
	store := NewSkillLog(dbtest.Open(t))
	c := NewCurator(cfg, "/data/skills", store, time.Now,
		func(context.Context, []string) (map[string][]string, error) { return nil, nil })
	if c.Dir != "/data/skills" || !slices.Equal(c.External, []string{"/ext"}) || c.Store != store ||
		c.Cfg != cfg.Curator || c.CronUsers == nil || c.Now == nil {
		t.Fatalf("%+v", c)
	}
}
