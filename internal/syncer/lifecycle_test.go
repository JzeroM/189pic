package syncer

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
)

// TestRunFailsWithoutAccounts verifies the run lifecycle end to end: a run is
// recorded, failures are attributed to the run, and the engine releases the
// job afterwards.
func TestRunFailsWithoutAccounts(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logs, err := logx.New(filepath.Join(dir, "logs"))
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()

	jobID, err := st.SaveJob(&store.Job{
		Name:       "未配置账号",
		SourcePath: "/影视",
		TargetPath: "/归档",
		Threads:    3,
	})
	if err != nil {
		t.Fatal(err)
	}

	e := New(st, logs)
	e.ReloadScheduler()
	runID, err := e.Start(jobID, "manual", false)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := e.Start(jobID, "manual", false); err == nil {
		t.Fatal("second start should be rejected while running")
	}

	var run *store.Run
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		run, err = st.Run(runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != "running" && run.FinishedAt != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if run == nil || run.Status != "failed" {
		t.Fatalf("run status = %+v", run)
	}
	if !strings.Contains(run.Error, "Cookie") {
		t.Fatalf("unexpected run error: %q", run.Error)
	}
	if e.IsRunning(jobID) {
		t.Fatal("job still marked running")
	}
}
