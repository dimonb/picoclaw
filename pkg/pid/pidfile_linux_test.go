package pid

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

// otherThreadID returns the ID of one of this process's threads that is not
// the process ID itself. The Go runtime always starts several threads.
func otherThreadID(t *testing.T) int {
	t.Helper()
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if tid, err := strconv.Atoi(task.Name()); err == nil && tid != os.Getpid() {
			return tid
		}
	}
	t.Fatal("process has a single thread")
	return 0
}

func TestIsProcessRunningIgnoresThreads(t *testing.T) {
	if !isProcessRunning(os.Getpid()) {
		t.Fatal("own process reported as not running")
	}
	if !isProcessRunning(os.Getppid()) {
		t.Fatal("parent process reported as not running")
	}
	if tid := otherThreadID(t); isProcessRunning(tid) {
		t.Fatalf("thread %d reported as a running process", tid)
	}
}

// A PID file written by another container on a shared volume can carry a number
// that is a thread of this process. It must not count as a running gateway.
func TestReadPidFileWithCheckThreadID(t *testing.T) {
	dir := tmpDir(t)
	raw, err := json.Marshal(PidFileData{PID: otherThreadID(t), Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidFilePath(dir), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if data := ReadPidFileWithCheck(dir); data != nil {
		t.Fatalf("PID file pointing at a thread accepted: PID %d", data.PID)
	}
}
