package cron

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dnwandana/tether-agent/internal/config"
)

// validate checks a job before the store saves it. It checks the fields of validateFields and
// the draft-only rules. Do not call it in a transaction: IsPrivate can query state.db, and
// state.db has one connection.
func (s *Store) validate(ctx context.Context, j Job) error {
	if err := s.validateFields(j); err != nil {
		return err
	}
	if j.DraftOnly {
		return s.checkDraftTarget(ctx, j)
	}
	return nil
}

// validateFields checks the schedule, the prompt or the script, the workdir, the toolsets,
// the skills, and the deliver value. It does no database query.
func (s *Store) validateFields(j Job) error {
	if j.Schedule == "" {
		return fmt.Errorf("cron: schedule is required: %s", formatHelp)
	}
	if j.NoAgent && j.Script == "" {
		return errors.New("cron: a no_agent job needs a script")
	}
	if !j.NoAgent && j.Prompt == "" {
		return errors.New("cron: a job needs a prompt, or no_agent with a script")
	}
	if j.Watch {
		if j.Script == "" {
			return errors.New("cron: watch needs a script")
		}
		if j.NoAgent {
			return errors.New("cron: watch cannot be used with no_agent")
		}
		// A bad schedule fails later in Parse with its own error.
		if sched, err := parse(j.Schedule, s.loc()); err == nil && sched.OneShot() {
			return errors.New("cron: watch needs a recurring schedule")
		}
	}
	if j.Effort != "" && !slices.Contains(config.EffortLevels, j.Effort) {
		return fmt.Errorf("cron: effort %q is not valid. Use one of: %s", j.Effort, strings.Join(config.EffortLevels, ", "))
	}
	if j.Workdir != "" {
		if !filepath.IsAbs(j.Workdir) {
			return fmt.Errorf("cron: workdir %q must be an absolute path", j.Workdir)
		}
		fi, err := os.Stat(j.Workdir)
		if err != nil {
			return fmt.Errorf("cron: workdir %q does not exist", j.Workdir)
		}
		if !fi.IsDir() {
			return fmt.Errorf("cron: workdir %q is not a folder", j.Workdir)
		}
	}
	for _, ts := range j.Toolsets {
		if ts == "" || (s.ValidToolset != nil && !s.ValidToolset(ts)) {
			return fmt.Errorf("cron: unknown toolset %q", ts)
		}
	}
	if slices.Contains(j.Skills, "") {
		return errors.New("cron: a skill name must not be empty")
	}
	return validateDeliver(j.Deliver)
}

// checkDraftTarget refuses a draft-only job whose target is not private.
func (s *Store) checkDraftTarget(ctx context.Context, j Job) error {
	if j.NoAgent {
		return errors.New("cron: a no_agent job cannot be draft-only, because it has no tools to remove")
	}
	t, local, err := resolveTarget(ctx, j, nil)
	switch {
	case err == nil && local:
		return nil
	case errors.Is(err, ErrNoTarget):
		// The run checks the real home target again.
		t = Target{Source: j.Origin.Source}
	case err != nil:
		return err
	}
	if t.Source == "" {
		// An old job with an empty origin counts as local, as before.
		t.Source = "local"
	}
	if !s.IsPrivate(ctx, t) {
		return fmt.Errorf("cron: %w", ErrDraftDeliver)
	}
	return nil
}

func validateDeliver(d string) error {
	switch d {
	case "", "origin", "local":
		return nil
	}
	if t, ok := ParseDeliver(d); ok && telegramChatRE.MatchString(t.ChatID) &&
		(t.ThreadID == "" || telegramThreadRE.MatchString(t.ThreadID)) {
		return nil
	}
	return fmt.Errorf("cron: deliver %q is not valid: use origin, local, or telegram:<chat_id>[:<thread_id>]", d)
}

// normalize trims the text fields and the list entries. validate then refuses an empty
// list entry.
func normalize(j Job) Job {
	j.Name = strings.TrimSpace(j.Name)
	j.Schedule = strings.TrimSpace(j.Schedule)
	j.Script = strings.TrimSpace(j.Script)
	j.Deliver = strings.TrimSpace(j.Deliver)
	j.Workdir = strings.TrimSpace(j.Workdir)
	j.Effort = strings.TrimSpace(j.Effort)
	if strings.TrimSpace(j.Prompt) == "" {
		j.Prompt = ""
	}
	j.Skills = trimList(j.Skills)
	j.Toolsets = trimList(j.Toolsets)
	if j.Model != nil && *j.Model == (ModelPin{}) {
		j.Model = nil
	}
	return j
}

func trimList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = strings.TrimSpace(v)
	}
	return out
}

func applyPatch(j *Job, p JobPatch) {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&j.Name, p.Name)
	set(&j.Schedule, p.Schedule)
	set(&j.Prompt, p.Prompt)
	set(&j.Script, p.Script)
	set(&j.Deliver, p.Deliver)
	set(&j.Workdir, p.Workdir)
	if p.NoAgent != nil {
		j.NoAgent = *p.NoAgent
	}
	if p.Skills != nil {
		j.Skills = append([]string(nil), (*p.Skills)...)
	}
	if p.Toolsets != nil {
		j.Toolsets = append([]string(nil), (*p.Toolsets)...)
	}
	if p.Model != nil {
		m := *p.Model
		j.Model = &m
	}
	if p.RepeatLeft != nil {
		j.RepeatLeft = *p.RepeatLeft
	}
	if p.Enabled != nil {
		j.Enabled = *p.Enabled
	}
	if p.DraftOnly != nil {
		j.DraftOnly = *p.DraftOnly
	}
	if p.Watch != nil {
		j.Watch = *p.Watch
	}
	if p.Continuity != nil {
		j.Continuity = *p.Continuity
	}
	set(&j.Effort, p.Effort)
	set(&j.ScriptSHA256, p.ScriptSHA256)
}

// taskChanged reports whether the edit changes what the job does. Such an edit starts a new
// count of failures in a row. The name, the target, and the repeat count are not part of the task.
func taskChanged(old, j Job) bool {
	samePin := func(a, b *ModelPin) bool {
		if a == nil || b == nil {
			return a == b
		}
		return *a == *b
	}
	return j.Prompt != old.Prompt || j.Script != old.Script || j.NoAgent != old.NoAgent ||
		!slices.Equal(j.Skills, old.Skills) || !samePin(j.Model, old.Model) ||
		!slices.Equal(j.Toolsets, old.Toolsets) || j.Workdir != old.Workdir || j.Schedule != old.Schedule ||
		j.DraftOnly != old.DraftOnly || j.Effort != old.Effort
}

func defaultRepeat(s Schedule) int {
	if s.OneShot() {
		return 1
	}
	return -1
}

// StoredName returns the name that Create stores for j: its name, or the default name.
func StoredName(j Job) string {
	j = normalize(j)
	if j.Name != "" {
		return j.Name
	}
	return defaultName(j)
}

// defaultName gives a job without a name the start of its prompt, or its script name (Hermes).
func defaultName(j Job) string {
	src := j.Prompt
	if j.NoAgent || src == "" {
		src = filepath.Base(j.Script)
	}
	src = strings.Join(strings.Fields(src), " ")
	if utf8.RuneCountInString(src) > 50 {
		src = string([]rune(src)[:50])
	}
	return src
}
