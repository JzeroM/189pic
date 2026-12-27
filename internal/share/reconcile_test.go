package share

import (
	"context"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/store"
)

func addFakeOwnFile(t *testing.T, fq *fakeQuark, dirName, fid, name string, size int64) {
	t.Helper()
	fq.mu.Lock()
	defer fq.mu.Unlock()
	fq.own["0"] = append(fq.own["0"], fakeEntry{FID: fid, Name: dirName, Dir: true})
	fq.paths["/"+dirName] = fid
	fq.own[fid] = append(fq.own[fid], fakeEntry{FID: fid + "-file", Name: name, Size: size})
}

func TestProgressReconcilesPreviouslySavedTargetFiles(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	// Share only contributes a new episode E02; target already has S01E01
	// from an earlier transfer with no share_saved record.
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["SF"] = []fakeEntry{}
	fq.addShareFile("SF", "S2", "E02.mkv", 200)
	addFakeOwnFile(t, fq, "existing", "D1", "怪奇物语.S01E01.HDR10.mkv", 100)

	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "怪奇物语", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/existing",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		TmdbMediaType: "tv", TmdbSeason: 1, TmdbTotalEpisodes: 4,
	})
	if res, err := m.CheckNow(context.Background(), id); err != nil || res.Saved != 1 {
		t.Fatalf("check res=%+v err=%v", res, err)
	}
	task, _ := st.ShareTask(id)
	saved, _ := st.ShareSavedList(id)
	prog := ComputeProgress(task, saved)
	if prog.Have != 2 || prog.Total != 4 || prog.Label != "已追更 2 / 4 集" {
		t.Fatalf("progress = %+v saved=%+v", prog, saved)
	}
	var synthetic bool
	for _, r := range saved {
		if r.SrcFID == "target:怪奇物语.S01E01.HDR10.mkv" && r.Season == 1 && r.Episode == 1 {
			synthetic = true
		}
	}
	if !synthetic {
		t.Fatalf("previous target file was not reconciled: %+v", saved)
	}
	// Repeated check is idempotent and does not duplicate records.
	if res, err := m.CheckNow(context.Background(), id); err != nil || res.Saved != 0 {
		t.Fatalf("second check res=%+v err=%v", res, err)
	}
	if again, _ := st.ShareSavedList(id); len(again) != len(saved) {
		t.Fatalf("saved records grew: before=%d after=%d", len(saved), len(again))
	}
}

func TestProgressExistingTargetFileSkippedButCounted(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	const name = "怪奇物语.S01E01.HDR10.mkv"
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["SF"] = []fakeEntry{}
	fq.addShareFile("SF", "S1", name, 100)
	addFakeOwnFile(t, fq, "existing", "D2", name, 100)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "怪奇物语", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/existing",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		TmdbMediaType: "tv", TmdbSeason: 1, TmdbTotalEpisodes: 4,
	})
	res, err := m.CheckNow(context.Background(), id)
	if err != nil || res.Saved != 0 || res.Skipped == 0 {
		t.Fatalf("check res=%+v err=%v", res, err)
	}
	task, _ := st.ShareTask(id)
	saved, _ := st.ShareSavedList(id)
	if prog := ComputeProgress(task, saved); prog.Have != 1 || prog.Total != 4 {
		t.Fatalf("progress = %+v saved=%+v", prog, saved)
	}
}

func TestProgressResetDoesNotReconcileOldTargetFiles(t *testing.T) {
	m, st, fq, _ := newShareTestEnv(t)
	const name = "怪奇物语.S01E01.HDR10.mkv"
	fq.shareRoot = []fakeEntry{{FID: "SF", Name: "剧集", Dir: true}}
	fq.children["SF"] = []fakeEntry{}
	fq.addShareFile("SF", "S1", name, 100)
	addFakeOwnFile(t, fq, "existing", "D3", name, 100)
	id, _ := st.SaveShareTask(&store.ShareTask{
		Name: "怪奇物语", ShareURL: "https://pan.quark.cn/s/abc", SavePath: "/existing",
		Extensions: "mkv", IntervalMinutes: 30, Enabled: false,
		TmdbMediaType: "tv", TmdbSeason: 1, TmdbTotalEpisodes: 4,
	})
	if _, err := m.CheckNow(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := st.ClearShareSaved(id); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetShareTaskState(id); err != nil {
		t.Fatal(err)
	}
	if err := st.SetShareTaskProgressResetAt(id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CheckNow(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	saved, _ := st.ShareSavedList(id)
	if len(saved) != 0 {
		t.Fatalf("old target files must not be reconciled after reset: %+v", saved)
	}
	task, _ := st.ShareTask(id)
	if prog := ComputeProgress(task, saved); prog.Have != 0 {
		t.Fatalf("progress after reset = %+v", prog)
	}
}
