package syncer

import (
	"encoding/json"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

// saveTransferSnapshot stores an immutable snapshot of a finished transfer
// run. It lives on the transfer node so deleting the job does not lose it.
func (e *Engine) saveTransferSnapshot(ar *ActiveRun, job *store.Job, status, errMsg string) {
	if e == nil || e.st == nil || ar == nil || job == nil {
		return
	}
	run, err := e.st.Run(ar.RunID)
	if err != nil || run == nil {
		return
	}
	if status != "" && run.Status == "" {
		run.Status = status
	}
	// Snapshots are only meaningful for runs that actually transferred files;
	// skipped-only, failed-only, empty or canceled-before-transfer runs are not
	// recorded.
	if run.OK <= 0 {
		return
	}
	items, _ := e.st.RunItems(ar.RunID)
	if items == nil {
		items = []store.RunItem{}
	}
	data := store.TransferSnapshotData{Task: *job, Run: *run, Files: items}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	finished := time.Now().Unix()
	if run.FinishedAt != nil {
		finished = run.FinishedAt.Unix()
	}
	snap := &store.TransferSnapshot{
		JobID: job.ID, JobName: job.Name, Trigger: run.Trigger, Status: run.Status,
		StartedAt: run.StartedAt.Unix(), FinishedAt: finished,
		Total: run.Total, OK: run.OK, Skipped: run.Skipped, Failed: run.Failed,
		Bytes: run.Bytes, Error: run.Error, SnapshotJSON: string(raw),
	}
	if _, err := e.st.SaveTransferSnapshot(snap); err != nil && e.logs != nil {
		e.logs.Warn(ar.RunID, "保存传输快照失败: %v", err)
	}
}
