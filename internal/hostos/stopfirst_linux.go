package hostos

import (
	"os"
	"strconv"
)

// StopFirst tells the kernel to stop the process pid before the gateway when the memory of the
// host is full. A child that the process starts later gets the same score. The score helps
// against accidents. It is not a security limit, because a program can lower its own score.
//
// Call it directly after the start of the process and before the code that calls Wait, so that
// the pid cannot belong to another process. It does nothing for a pid of 0 or less. It ignores
// each error, because the command must also run when the write fails.
func StopFirst(pid int) {
	if pid <= 0 {
		return
	}
	// os.WriteFile is not used, because it also creates a missing file.
	f, err := os.OpenFile("/proc/"+strconv.Itoa(pid)+"/oom_score_adj", os.O_WRONLY, 0)
	if err != nil {
		return
	}
	// 1000 is the maximum score.
	_, _ = f.WriteString("1000")
	_ = f.Close()
}
