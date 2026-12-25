package hostos

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// score returns the memory-stop score of the process pid.
func score(t *testing.T, pid int) string {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestStopFirstSetsTheScoreOfTheChild(t *testing.T) {
	own := score(t, os.Getpid())
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	StopFirst(cmd.Process.Pid)
	if got := score(t, cmd.Process.Pid); got != "1000" {
		t.Fatalf("the child has the score %s, want 1000", got)
	}
	if got := score(t, os.Getpid()); got != own {
		t.Fatalf("the score of the test process changed from %s to %s", own, got)
	}
}

func TestStopFirstReachesALaterGrandchild(t *testing.T) {
	// The shell starts the second sleep after the write.
	cmd := exec.Command("sh", "-c", "sleep 0.3; sleep 30 & echo $!; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	StopFirst(cmd.Process.Pid)
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	if got := score(t, pid); got != "1000" {
		t.Fatalf("the grandchild has the score %s, want 1000", got)
	}
}

func TestStopFirstIgnoresABadPid(t *testing.T) {
	own := score(t, os.Getpid())
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []int{0, -1, ended.Process.Pid} {
		StopFirst(pid)
	}
	if got := score(t, os.Getpid()); got != own {
		t.Fatalf("the score of the test process changed from %s to %s", own, got)
	}
}
