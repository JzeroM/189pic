package syncer

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/store"
)

func TestTaskStopMovesRunningAndPausedToResumableItems(t *testing.T) {
	t.Setenv("Q2T_FILE_PARALLEL", "")
	e, stStore, dataDir := newCheckpointTestEngine(t)
	job := testJob("可续传任务", "/夸克/R")
	job.FileParallel = 1
	id, err := stStore.SaveJob(job)
	if err != nil {
		t.Fatal(err)
	}
	job.ID = id
	runID, err := stStore.CreateRun(id, "manual")
	if err != nil {
		t.Fatal(err)
	}
	// Checkpoint for a.mkv gives the stopping message an accepted count.
	writeTestCheckpoint(t, dataDir, "/夸克/R/a.mkv", 1024, 0)
	files := testQueueFiles("", "a.mkv", "b.mkv", "c.mkv")
	ar := &ActiveRun{JobID: id, RunID: runID, JobName: job.Name, Started: time.Now(), files: map[string]*FileProgress{}}
	ar.initFiles(files, 4)
	e.active[id] = ar
	st := &runState{job: job, ar: ar}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan string, 4)
	process := func(fctx context.Context, _ *runState, f sourceFile) string {
		// Persist one run item for the running file, simulating processFile.
		itemID, _ := stStore.AddRunItem(runID, f.entry.Name, f.src, "/t/"+f.entry.Name+".cas", f.entry.Size)
		ar.updateFile(f.entry.Name, 512, 256, 100, 50)
		_ = itemID
		started <- f.entry.Name
		<-fctx.Done()
		return stopStatus(fctx)
	}
	done := make(chan struct{})
	go func() {
		e.runFileQueueWith(ctx, st, files, process)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("file did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("queue did not stop")
	}
	snap := ar.Snapshot()
	statuses := map[string]string{}
	for _, f := range snap.Files {
		statuses[f.Name] = f.Status
	}
	if statuses["a.mkv"] != "resumable" {
		t.Fatalf("running file status = %q, want resumable (all=%v)", statuses["a.mkv"], statuses)
	}
	for _, name := range []string{"b.mkv", "c.mkv"} {
		if statuses[name] != "canceled" {
			t.Fatalf("queued file %s status = %q, want canceled", name, statuses[name])
		}
	}
	items, err := stStore.RunItems(runID)
	if err != nil || len(items) == 0 {
		t.Fatalf("run items = %+v err=%v", items, err)
	}
	if items[0].Status != "resumable" || items[0].Progress == 0 || items[0].Error == "" {
		t.Fatalf("resumable run item = %+v", items[0])
	}
	ok, err := stStore.RunHasResumableItems(runID)
	if err != nil || !ok {
		t.Fatalf("RunHasResumableItems = %v err=%v", ok, err)
	}
}

func TestSaveTransferSnapshotOnRunEnd(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/data.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logs, _ := logx.New("")
	jobID, _ := st.SaveJob(&store.Job{Name: "快照", SourcePath: "/s", TargetPath: "/t", Enabled: true})
	job, _ := st.Job(jobID)
	runID, _ := st.CreateRun(jobID, "manual")
	itemID, _ := st.AddRunItem(runID, "a.mkv", "/s/a.mkv", "/t/a.mkv.cas", 1024)
	_ = st.FinishRunItem(itemID, "success", "", false, 100, 90)
	_ = st.FinishRun(runID, "success", 1, 1, 0, 0, 1024, "")
	e := &Engine{st: st, logs: logs}
	ar := &ActiveRun{RunID: runID, JobID: jobID, JobName: "快照"}
	e.saveTransferSnapshot(ar, job, "success", "")
	list, err := st.TransferSnapshots()
	if err != nil || len(list) != 1 {
		t.Fatalf("snapshots = %+v err=%v", list, err)
	}
	full, err := st.TransferSnapshot(list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var data store.TransferSnapshotData
	if err := json.Unmarshal([]byte(full.SnapshotJSON), &data); err != nil {
		t.Fatal(err)
	}
	if data.Task.Name != "快照" || data.Run.Status != "success" || len(data.Files) != 1 || data.Files[0].DownloadSpeed != 100 {
		t.Fatalf("snapshot data = %+v", data)
	}
	// Deleting the task keeps the run snapshot.
	if err := st.DeleteJob(jobID); err != nil {
		t.Fatal(err)
	}
	list, _ = st.TransferSnapshots()
	if len(list) != 1 {
		t.Fatalf("snapshot lost after job delete: %+v", list)
	}
}
