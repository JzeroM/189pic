package syncer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/store"
)

func TestEpisodeCASKeyIgnoresQualityButNotShowSeasonEpisode(t *testing.T) {
	a, ok := episodeCASKey("", "怪奇物语.S01E01.HDR10.mkv")
	b, ok2 := episodeCASKey("", "怪奇物语.S01E01.1080P.mp4")
	if !ok || !ok2 || a != b {
		t.Fatalf("quality variants keys = %q/%v %q/%v", a, ok, b, ok2)
	}
	if c, ok := episodeCASKey("", "怪奇物语.S01E02.1080P.mp4"); !ok || c == a {
		t.Fatalf("different episode key = %q ok=%v", c, ok)
	}
	if c, ok := episodeCASKey("", "另一部剧.S01E01.1080P.mp4"); !ok || c == a {
		t.Fatalf("different show key = %q ok=%v", c, ok)
	}
	if c, ok := episodeCASKey("", "怪奇物语.S02E01.1080P.mp4"); !ok || c == a {
		t.Fatalf("different season key = %q ok=%v", c, ok)
	}
	// Folder-inherited season/title also produce the same identity.
	if c, ok := episodeCASKey("怪奇物语/Season 1", "E01.1080P.mp4"); !ok || c != a {
		t.Fatalf("folder context key = %q ok=%v, want %q", c, ok, a)
	}
}

func TestEpisodeCASKeyExcludesMoviesSpecialsAndRanges(t *testing.T) {
	for _, name := range []string{
		"沙丘.2021.1080p.mkv",
		"沙丘.2021.2160p.mkv",
		"Show.S01E01-E02.1080p.mkv",
		"Show.OVA.1080p.mkv",
	} {
		if key, ok := episodeCASKey("", name); ok {
			t.Fatalf("episodeCASKey(%q) = %q, want no episode key", name, key)
		}
	}
}

func TestGateTaskPrefilterSkipsSameEpisodeVariant(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gate     bool
		wantSkip int
		wantKeep bool
	}{
		{"gate-skips-episode-variant", true, 1, false},
		{"ordinary-keeps-multi-version", false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(filepath.Join(dir, "data.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			logs, _ := logx.New("")
			jobID, err := st.SaveJob(&store.Job{
				Name: tc.name, SourcePath: "/源", TargetPath: "/目标", Exts: "mkv,mp4",
				ExternalGate: tc.gate, DeleteSource: true, SkipExistingCAS: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			job, _ := st.Job(jobID)
			e := &Engine{st: st, logs: logs}
			now := time.Unix(100, 0)
			src := "/源/怪奇物语/Season 1/怪奇物语.S01E01.1080P.mp4"
			files := []sourceFile{{
				entry:  quark.Entry{FID: "N1", Name: "怪奇物语.S01E01.1080P.mp4", Size: 200, Modified: now},
				relDir: "怪奇物语/Season 1",
				src:    src,
			}}
			rs := &runState{
				engine: e, job: job, ar: &ActiveRun{JobID: jobID},
				dirIDs:   map[string]string{"": "TROOT", "怪奇物语": "SHOW", "怪奇物语/Season 1": "S1"},
				ledger:   ledgerFromScan(files, "mkv,mp4", st),
				casNames: map[string]map[string]bool{"怪奇物语/Season 1": {"怪奇物语.S01E01.HDR10.mkv.cas": true}},
			}
			// Prime all CAS indexes from the existing HDR10 CAS.
			rs.casStems = map[string]map[string]string{}
			rs.casEpisodes = map[string]map[string]string{}
			rs.casStems["怪奇物语/Season 1"] = map[string]string{"怪奇物语.s01e01.hdr10": "怪奇物语.S01E01.HDR10.mkv.cas"}
			rs.markCAS("怪奇物语/Season 1", "怪奇物语.S01E01.HDR10.mkv.cas")

			pending, skipped := e.prefilterCompletedFiles(context.Background(), rs, files)
			if skipped != tc.wantSkip {
				t.Fatalf("skipped = %d, want %d", skipped, tc.wantSkip)
			}
			if tc.wantKeep && (len(pending) != 1 || pending[0].entry.Name != files[0].entry.Name) {
				t.Fatalf("pending = %+v, want variant kept", pending)
			}
			if !tc.wantKeep && len(pending) != 0 {
				t.Fatalf("pending = %+v, want variant skipped", pending)
			}
			done, _ := st.IsDone(jobID, src, 200, now.UnixMilli())
			if done != tc.gate {
				t.Fatalf("done = %v, want %v", done, tc.gate)
			}
		})
	}
}

func TestGateTaskPrefilterKeepsDifferentMoviesAndEpisodes(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	logs, _ := logx.New("")
	jobID, _ := st.SaveJob(&store.Job{
		Name: "gate", SourcePath: "/源", TargetPath: "/目标", Exts: "mkv,mp4",
		ExternalGate: true, SkipExistingCAS: true,
	})
	job, _ := st.Job(jobID)
	e := &Engine{st: st, logs: logs}
	now := time.Unix(100, 0)
	files := []sourceFile{
		{entry: quark.Entry{FID: "M", Name: "沙丘.2021.2160p.mkv", Size: 10, Modified: now}, relDir: "", src: "/源/沙丘.2021.2160p.mkv"},
		{entry: quark.Entry{FID: "E", Name: "怪奇物语.S01E02.1080P.mp4", Size: 20, Modified: now}, relDir: "", src: "/源/怪奇物语.S01E02.1080P.mp4"},
	}
	rs := &runState{
		engine: e, job: job, ar: &ActiveRun{JobID: jobID},
		dirIDs:   map[string]string{"": "TROOT"},
		ledger:   ledgerFromScan(files, "mkv,mp4", st),
		casNames: map[string]map[string]bool{"": {"沙丘.2021.1080p.mkv.cas": true, "怪奇物语.S01E01.HDR10.mkv.cas": true}},
	}
	rs.casStems = map[string]map[string]string{}
	rs.casEpisodes = map[string]map[string]string{}
	rs.markCAS("", "沙丘.2021.1080p.mkv.cas")
	rs.markCAS("", "怪奇物语.S01E01.HDR10.mkv.cas")
	pending, skipped := e.prefilterCompletedFiles(context.Background(), rs, files)
	if skipped != 0 || len(pending) != 2 {
		t.Fatalf("pending=%+v skipped=%d, want both movies/episode kept", pending, skipped)
	}
}

func TestGateWatchIgnoresEpisodeVariantWithExistingCAS(t *testing.T) {
	for _, gate := range []bool{true, false} {
		name := "ordinary"
		if gate {
			name = "gate"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(filepath.Join(dir, "data.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			tree := newFakeQuarkTree()
			tree.addDir("0", "D", "D")
			tree.addFile("D", "F1", "怪奇物语.S01E01.1080P.mp4", 100)
			qsrv := tree.server(t)
			q := quark.New(quark.Options{Cookie: "a=b"})
			q.SetTestBase(qsrv.URL)

			mux := http.NewServeMux()
			mux.HandleFunc("/listFiles.action", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("folderId") {
				case "-11":
					fmt.Fprint(w, `{"fileListAO":{"count":1,"folderList":[{"id":"T0","name":"目标"}],"fileList":[]}}`)
				case "T0":
					fmt.Fprint(w, `{"fileListAO":{"count":1,"folderList":[],"fileList":[{"id":"C1","name":"怪奇物语.S01E01.HDR10.mkv.cas","size":1}]}}`)
				default:
					fmt.Fprint(w, `{"fileListAO":{"count":0,"folderList":[],"fileList":[]}}`)
				}
			})
			csrv := httptest.NewServer(mux)
			t.Cleanup(csrv.Close)
			c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
			c.SetTestBase(csrv.URL, csrv.URL, csrv.URL, csrv.URL)

			logs, _ := logx.New("")
			e := &Engine{
				st: st, logs: logs, quarkCli: q, c189: c,
				active:        map[int64]*ActiveRun{},
				cooldownUntil: map[string]time.Time{},
				watchErrSeen:  map[int64]watchScanError{},
			}
			jobID, err := st.SaveJob(&store.Job{
				Name: name, SourcePath: "/D", TargetPath: "/目标", Exts: "mp4,mkv",
				ExternalGate: gate, SkipExistingCAS: true, Enabled: true,
				TriggerMode: "interval", IntervalMinutes: 0,
			})
			if err != nil {
				t.Fatal(err)
			}
			job, _ := st.Job(jobID)
			has, err := e.checkWatchWork(job)
			if err != nil {
				t.Fatal(err)
			}
			if gate && has {
				t.Fatal("gate watch must not report work when the episode already has CAS")
			}
			if !gate && !has {
				t.Fatal("ordinary watch must report work for a different-named version")
			}
		})
	}
}

func TestGateProcessFileSkipsEpisodeVariantWithoutDeletingSource(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tree := newFakeQuarkTree()
	tree.addDir("0", "D", "D")
	tree.addFile("D", "F1", "怪奇物语.S01E01.1080P.mp4", 100)
	qsrv := tree.server(t)
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(qsrv.URL)
	logs, _ := logx.New("")
	jobID, err := st.SaveJob(&store.Job{
		Name: "gate", SourcePath: "/D", TargetPath: "/目标", Exts: "mp4,mkv",
		ExternalGate: true, DeleteSource: true, SkipExistingCAS: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	job, _ := st.Job(jobID)
	e := &Engine{st: st, logs: logs, quarkCli: q, dataDir: dir}
	now := time.Unix(100, 0)
	f := sourceFile{
		entry: quark.Entry{FID: "F1", Name: "怪奇物语.S01E01.1080P.mp4", Size: 100, Modified: now},
		src:   "/D/怪奇物语.S01E01.1080P.mp4",
	}
	ar := &ActiveRun{RunID: 1, Started: time.Now(), files: map[string]*FileProgress{}}
	ar.beginFile(f.entry.Name, f.entry.Name, f.entry.Size)
	rs := &runState{
		engine: e, job: job, ar: ar, q: q,
		targetRootID: "TROOT", srcRootID: "ROOT",
		dirIDs:   map[string]string{"": "TROOT"},
		casNames: map[string]map[string]bool{"": {"怪奇物语.S01E01.HDR10.mkv.cas": true}},
	}
	rs.markCAS("", "怪奇物语.S01E01.HDR10.mkv.cas")
	if out := e.processFile(context.Background(), rs, f); out != "skipped" {
		t.Fatalf("outcome = %q, want skipped", out)
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	for _, en := range tree.dirs["D"] {
		if en.FID == "F1" {
			return // gate task must keep the Quark source
		}
	}
	t.Fatal("gate task deleted Quark source in episode CAS skip branch")
}

func TestOrdinaryMultiVersionSourcesCleanUpAfterBothHaveCAS(t *testing.T) {
	_, st, tree := newCleanupFixture(t)
	names := []string{
		"A/Season01/怪奇物语.S01E01.HDR10.mkv",
		"A/Season01/怪奇物语.S01E01.1080P.mp4",
	}
	l := ledgerFor(names...)
	for _, n := range names {
		l.markCAS(n)
	}
	// Replace the fixture's episode files with the two multi-version files.
	tree.mu.Lock()
	tree.dirs["S01"] = []quark.Entry{
		{FID: "V1", Name: "怪奇物语.S01E01.HDR10.mkv", Size: 1 << 30},
		{FID: "V2", Name: "怪奇物语.S01E01.1080P.mp4", Size: 1 << 30},
	}
	tree.nameOf["V1"] = "怪奇物语.S01E01.HDR10.mkv"
	tree.nameOf["V2"] = "怪奇物语.S01E01.1080P.mp4"
	tree.mu.Unlock()
	e := &Engine{logs: mustLogs(t)}
	e.cleanupSourceDirs(context.Background(), st, "ROOT", l)
	tree.mu.Lock()
	defer tree.mu.Unlock()
	joined := strings.Join(tree.deleted, ",")
	if !strings.Contains(joined, "怪奇物语.S01E01.HDR10.mkv") || !strings.Contains(joined, "怪奇物语.S01E01.1080P.mp4") {
		t.Fatalf("both versions should be deleted from source, got %v", tree.deleted)
	}
	if _, ok := tree.dirs["S01"]; ok {
		t.Fatal("completed multi-version season folder should be deleted")
	}
}
