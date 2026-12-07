package setup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/dnwandana/tether-agent/internal/browser"
	"github.com/dnwandana/tether-agent/internal/checkpoint"
	"github.com/dnwandana/tether-agent/internal/config"
	"github.com/dnwandana/tether-agent/internal/hostos"
	"github.com/dnwandana/tether-agent/internal/memory"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// HostChecks checks the optional host programs: Chrome, python3, pdftotext, git, ffmpeg, and
// the programs of the TTS and STT commands. A missing program is a warning, and the detail
// names the feature that is lost.
func (d *Doctor) HostChecks(cfg *config.Config) []Check {
	var out []Check

	chrome := Check{Name: "chrome", Status: StatusOK}
	if p, err := browser.DetectChrome(cfg.Browser.ChromePath, d.lookPath, d.getenv, runtime.GOOS); err != nil {
		chrome.Status = StatusWarn
		chrome.Detail = "not found, so the browser_* tools fail"
		chrome.Next = hostos.Hint("chrome") + ", or set browser.chrome_path"
	} else {
		chrome.Detail = p
	}
	out = append(out, chrome)

	out = append(out,
		d.program("python3", "execute_code is off", hostos.Hint("python3")),
		d.program("pdftotext", "the agent cannot read the text of PDF files", hostos.Hint("pdftotext")),
		d.program("git", "skills install and update cannot fetch from a git URL", hostos.Hint("git")))

	ffmpeg := d.program("ffmpeg", "Telegram voice replies go as audio files, and whisper-cli cannot convert voice notes",
		hostos.Hint("ffmpeg"))
	if ffmpeg.Status != StatusOK && !voiceOn(cfg) {
		ffmpeg = Check{Name: "ffmpeg", Status: StatusOK, Detail: "not found; Telegram voice is off, so nothing needs it"}
	}
	out = append(out, ffmpeg)

	if prog := commandProgram(cfg.Media.TTS); prog != "" {
		out = append(out, d.program(prog, "text_to_speech fails", hostos.Hint(filepath.Base(prog))+", or change media.tts"))
	}
	if prog := commandProgram(cfg.Media.STT); prog != "" {
		out = append(out, d.program(prog, "transcribe_audio and the voice note transcripts fail",
			hostos.Hint(filepath.Base(prog))+", or change media.stt"))
	}
	return out
}

// program checks one host program. lost names the feature that a missing program stops.
func (d *Doctor) program(name, lost, install string) Check {
	p, err := d.lookPath(name)
	if err != nil || p == "" {
		return Check{Name: name, Status: StatusWarn, Detail: "not found, so " + lost, Next: install}
	}
	return Check{Name: name, Status: StatusOK, Detail: p}
}

// voiceOn reports whether Telegram can get or send voice notes: Telegram is on and a
// speech backend is set.
func voiceOn(cfg *config.Config) bool {
	return cfg.Telegram.Enabled && (cfg.Media.TTS.Backend != "" || cfg.Media.STT.Backend != "")
}

// commandProgram returns the program of a command template backend, or "" for another
// backend.
func commandProgram(b config.MediaBackend) string {
	if b.Backend != "command" {
		return ""
	}
	fields := strings.Fields(b.Command)
	if len(fields) == 0 {
		return ""
	}
	prog := fields[0]
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(prog, "~/") {
		prog = filepath.Join(home, prog[2:])
	}
	return prog
}

// checkDisk checks the free disk space of the data folder.
func (d *Doctor) checkDisk(minFree uint64) Check {
	c := Check{Name: "disk", Status: StatusOK}
	dir := d.DataDir
	// The data folder can be missing before the first run. Use the nearest parent.
	for {
		if _, err := os.Stat(dir); err == nil || filepath.Dir(dir) == dir {
			break
		}
		dir = filepath.Dir(dir)
	}
	free := d.freeBytes
	if free == nil {
		free = statfsFree
	}
	n, err := free(dir)
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot read the free space: "+err.Error(), "check the disk of "+dir
		return c
	}
	c.Detail = fmt.Sprintf("%.1f GB free in %s", float64(n)/(1<<30), dir)
	if n < minFree {
		c.Status = StatusWarn
		c.Next = "free some disk space; the logs, the cache, and state.db need room"
	}
	return c
}

// checkCheckpoints shows whether the file checkpoints of /rollback are on, whether git 2.32
// or later is there for them, and the size of the store.
func (d *Doctor) checkCheckpoints(ctx context.Context, cfg *config.Config) Check {
	c := Check{Name: "checkpoints", Status: StatusOK}
	if !cfg.Checkpoints.Enabled {
		c.Detail = "off (checkpoints.enabled: false)"
		return c
	}
	noGit := func() Check {
		c.Status, c.Detail = StatusWarn, "on, but git 2.32 or later is not installed"
		c.Next = "install git 2.32 or later, or set checkpoints.enabled: false"
		return c
	}
	bin, err := d.lookPath("git")
	if err != nil {
		return noGit()
	}
	gctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Doctor.CheckTimeoutS)*time.Second)
	defer cancel()
	if checkpoint.CheckGit(gctx, bin) != nil {
		return noGit()
	}
	n, err := checkpoint.StoreSize(d.DataDir)
	if err != nil {
		c.Status, c.Detail = StatusWarn, "on; cannot read the size of the store: "+err.Error()
		c.Next = "check the mode of " + filepath.Join(d.DataDir, "checkpoints")
		return c
	}
	c.Detail = fmt.Sprintf("on; the store uses %.1f MB of %d MB", float64(n)/(1<<20), cfg.Checkpoints.MaxTotalSizeMB)
	return c
}

// checkMemory lists the entries of memory.md and user_profile.md that the memory threat scan
// blocks. The prompt shows a BLOCKED line in place of such an entry. entryMax is
// memory.entry_max_chars, so the check blocks the same entries as the prompt. A value of 0 or
// less uses the default limit.
func (d *Doctor) checkMemory(entryMax int) Check {
	c := Check{Name: "memory", Status: StatusOK}
	dir := filepath.Join(d.DataDir, "memory")
	// Open makes the folder, so look first.
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		c.Detail = "no memory yet"
		return c
	}
	st, err := memory.Open(dir, 0, 0, 0)
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot open the memory store: "+err.Error(), "check the folder "+dir
		return c
	}
	var items []string
	var firstID string
	for _, t := range []struct{ target, file string }{
		{memory.TargetMemory, "memory.md"},
		{memory.TargetUser, "user_profile.md"},
		{memory.TargetRule, "rules.md"},
	} {
		entries, err := st.ReadEntries(t.target)
		if err != nil {
			c.Status, c.Detail, c.Next = StatusWarn, "cannot read "+t.file+": "+err.Error(), "check the file "+filepath.Join(dir, t.file)
			return c
		}
		for _, e := range entries {
			if _, blocked := tools.MemoryBlockedLineWithin(e, entryMax); !blocked {
				continue
			}
			id := tools.MemoryEntryID(e)
			if firstID == "" {
				firstID = id
			}
			items = append(items, t.file+" "+id+" ("+strings.Join(tools.MemoryThreatIDsWithin(e, entryMax), ", ")+")")
		}
	}
	if len(items) == 0 {
		c.Detail = "no blocked entries"
		return c
	}
	c.Status = StatusWarn
	noun := "entries"
	if len(items) == 1 {
		noun = "entry"
	}
	c.Detail = fmt.Sprintf("%d blocked %s: %s", len(items), noun, strings.Join(items, "; "))
	c.Next = "ask the agent to remove each entry with the memory tool, for example: remove " + firstID
	return c
}

// checkDataDir warns when other users can read the data folder. app.New also tightens the
// mode. The check gives a warning, not a failure, because some file systems have no Unix modes.
func (d *Doctor) checkDataDir() Check {
	c := Check{Name: "data folder", Status: StatusOK}
	info, err := os.Stat(d.DataDir)
	if errors.Is(err, fs.ErrNotExist) {
		c.Detail = "not created yet"
		return c
	}
	if err != nil {
		c.Status, c.Detail, c.Next = StatusWarn, "cannot read the data folder: "+err.Error(), "check the permissions of "+filepath.Dir(d.DataDir)
		return c
	}
	perm := info.Mode().Perm()
	if perm&0o077 == 0 {
		c.Detail = fmt.Sprintf("mode %04o", perm)
		return c
	}
	c.Status = StatusWarn
	kept := d.modesKept
	if kept == nil {
		kept = probeModes
	}
	if kept(d.DataDir) {
		c.Detail = fmt.Sprintf("mode %04o: other users can read the data folder", perm)
		c.Next = "chmod 700 " + d.DataDir
		return c
	}
	c.Detail = fmt.Sprintf("mode %04o; the file system does not keep Unix modes", perm)
	c.Next = "move the data folder to a Linux file system and set TETHER_HOME to it"
	return c
}

// probeModes reports whether the file system of dir keeps Unix modes. It returns false only
// when a file keeps no mode of 0600 after a chmod.
func probeModes(dir string) bool {
	f, err := os.CreateTemp(dir, ".doctor-mode-*")
	if err != nil {
		return true
	}
	name := f.Name()
	_ = f.Close()
	defer os.Remove(name)
	if err := os.Chmod(name, 0o600); err != nil {
		return true
	}
	info, err := os.Stat(name)
	if err != nil {
		return true
	}
	return info.Mode().Perm() == 0o600
}

// statfsFree returns the free bytes of the file system of dir for a normal user.
func statfsFree(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
