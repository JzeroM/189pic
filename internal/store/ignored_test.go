package store

import (
	"path/filepath"
	"testing"
)

func TestIgnoredFilesRecordAndClear(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	jobID, err := st.SaveJob(&Job{Name: "j", SourcePath: "/a", TargetPath: "/b", Exts: "mkv", Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddIgnoredFile(IgnoredFile{JobID: jobID, SrcPath: "/a/x.mkv", SrcFID: "F1", Size: 10, SrcUpdated: 20, Reason: "失败原因"}); err != nil {
		t.Fatal(err)
	}
	m, err := st.IgnoredFiles(jobID)
	if err != nil || len(m) != 1 || m["/a/x.mkv"].Size != 10 || m["/a/x.mkv"].Reason != "失败原因" {
		t.Fatalf("ignored = %+v err=%v", m, err)
	}
	// Upsert same path.
	if err := st.AddIgnoredFile(IgnoredFile{JobID: jobID, SrcPath: "/a/x.mkv", SrcFID: "F1", Size: 11, SrcUpdated: 20}); err != nil {
		t.Fatal(err)
	}
	m, _ = st.IgnoredFiles(jobID)
	if m["/a/x.mkv"].Size != 11 || m["/a/x.mkv"].Reason != "" {
		t.Fatalf("upserted = %+v", m["/a/x.mkv"])
	}
	if err := st.ClearDone(jobID); err != nil {
		t.Fatal(err)
	}
	m, _ = st.IgnoredFiles(jobID)
	if len(m) != 0 {
		t.Fatalf("ClearDone should clear ignored files: %+v", m)
	}
	if err := st.AddIgnoredFile(IgnoredFile{JobID: jobID, SrcPath: "/a/y.mkv", Size: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteJob(jobID); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.IgnoredFiles(jobID); len(m) != 0 {
		t.Fatalf("DeleteJob should clear ignored files: %+v", m)
	}
}
