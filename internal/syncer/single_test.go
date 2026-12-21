package syncer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
)

func TestTransferChannelSelection(t *testing.T) {
	t.Setenv("Q2T_TRANSFER_MODE", "")
	if transferChannel("") != "hybrid" || transferChannel("bogus") != "hybrid" {
		t.Fatal("default must be hybrid (read a few + parallel upload)")
	}
	if transferChannel("parallel") != "parallel" || transferChannel("auto") != "auto" {
		t.Fatal("explicit modes broken")
	}
	t.Setenv("Q2T_TRANSFER_MODE", "parallel")
	if transferChannel("single") != "parallel" {
		t.Fatal("env must override setting")
	}
}

func TestBackoffLadder(t *testing.T) {
	want := []time.Duration{2 * time.Second, 6 * time.Second, 15 * time.Second, 60 * time.Second}
	if len(backoffDelays) != len(want) {
		t.Fatalf("ladder length = %d", len(backoffDelays))
	}
	for i := range want {
		if backoffDelays[i] != want[i] {
			t.Fatalf("delay %d = %s, want %s", i, backoffDelays[i], want[i])
		}
	}
	for i := 1; i < len(backoffDelays); i++ {
		if backoffDelays[i] <= backoffDelays[i-1] {
			t.Fatal("backoff must escalate")
		}
	}
}

func TestCooldownLifecycle(t *testing.T) {
	logs, _ := logx.New("")
	e := &Engine{logs: logs, cooldownUntil: map[string]time.Time{}}

	if e.inCooldown(1, "FID") {
		t.Fatal("no cooldown expected initially")
	}
	e.markCooldown(1, "FID", 0) // zero duration must be a no-op
	if e.inCooldown(1, "FID") {
		t.Fatal("zero duration must not cool down")
	}
	e.markCooldown(1, "FID", 50*time.Millisecond)
	if !e.inCooldown(1, "FID") {
		t.Fatal("cooldown not recorded")
	}
	if e.cooldownLeft(1, "FID", time.Minute) <= 0 {
		t.Fatal("cooldownLeft should be positive")
	}
	// Different job is independent.
	if e.inCooldown(2, "FID") {
		t.Fatal("cooldown leaked across jobs")
	}
	time.Sleep(80 * time.Millisecond)
	if e.inCooldown(1, "FID") {
		t.Fatal("cooldown should expire")
	}

	e.markCooldown(1, "FID", time.Minute)
	e.clearCooldown(1, "FID")
	if e.inCooldown(1, "FID") {
		t.Fatal("clearCooldown failed")
	}
}

// TestSingleStreamMatchesParallelHashes pins the core promise of the merged
// design: the OpenList-style single stream and the parallel channel must
// produce identical digests (and identical CAS payloads).
func TestSingleStreamMatchesParallelHashes(t *testing.T) {
	payload := make([]byte, 2*1024*1024+4097) // 2 slices + tail at 1 MiB
	for i := range payload {
		payload[i] = byte(i*29 + 11)
	}
	const sliceSize = int64(1024 * 1024)

	singleFx, singleSrv := newStreamFixture(t, payload, false)
	singleFx.acceptSlice = sliceSize
	singleQ := quark.New(quark.Options{Cookie: "a=b"})
	singleQ.SetTestBase(singleSrv.URL)
	singleC := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	singleC.SetTestBase(singleSrv.URL, singleSrv.URL, singleSrv.URL, singleSrv.URL)

	parallelFx, parallelSrv := newStreamFixture(t, payload, false)
	parallelFx.acceptSlice = sliceSize
	parallelQ := quark.New(quark.Options{Cookie: "a=b"})
	parallelQ.SetTestBase(parallelSrv.URL)
	parallelC := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	parallelC.SetTestBase(parallelSrv.URL, parallelSrv.URL, parallelSrv.URL, parallelSrv.URL)

	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "m.mkv", Size: int64(len(payload))}}

	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "t"}

	single, err := e.streamTransferSingle(context.Background(), ar, singleQ, singleC, f, "-11", sliceSize, 3, nil)
	if err != nil {
		t.Fatalf("single stream: %v", err)
	}
	parallel, err := e.streamTransfer(context.Background(), ar, parallelQ, parallelC, f, "-11", sliceSize, 3, nil)
	if err != nil {
		t.Fatalf("parallel stream: %v", err)
	}

	if single.Hashes.MD5 != parallel.Hashes.MD5 {
		t.Fatalf("md5 differs: %s vs %s", single.Hashes.MD5, parallel.Hashes.MD5)
	}
	if single.Hashes.SliceMD5 != parallel.Hashes.SliceMD5 {
		t.Fatalf("slice md5 differs: %s vs %s", single.Hashes.SliceMD5, parallel.Hashes.SliceMD5)
	}
	if len(single.Hashes.SliceMD5s) != len(parallel.Hashes.SliceMD5s) {
		t.Fatalf("slice_md5s count differs: %d vs %d", len(single.Hashes.SliceMD5s), len(parallel.Hashes.SliceMD5s))
	}
	// Both equal a plain sequential hash.
	h := cas.NewHasher(sliceSize)
	if _, err := h.Write(payload); err != nil {
		t.Fatal(err)
	}
	want := h.Hashes()
	if single.Hashes.MD5 != want.MD5 || single.Hashes.SliceMD5 != want.SliceMD5 {
		t.Fatal("single stream hash != sequential hash")
	}
	if !strings.EqualFold(single.Hashes.SliceMD5s[0], want.SliceMD5s[0]) {
		t.Fatal("first slice digest differs")
	}
}

// TestStreamFileWithRetryReFetchesLink: a failing channel is retried and the
// download link is requested again on every attempt.
func TestStreamFileWithRetryReFetchesLink(t *testing.T) {
	old := backoffDelays
	backoffDelays = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { backoffDelays = old }()

	linkCalls := 0
	srv := failingLinkServer(t, &linkCalls)

	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv, srv, srv, srv)

	logs, _ := logx.New("")
	e := &Engine{logs: logs}
	ar := &ActiveRun{JobName: "t"}
	f := sourceFile{entry: quark.Entry{FID: "FID", Name: "x.mkv", Size: 1024}}

	_, err := e.streamFileWithRetry(context.Background(), ar, q, c, f, "-11", 1024, 2, "single", nil)
	if err == nil {
		t.Fatal("expected failure")
	}
	if linkCalls < 2 {
		t.Fatalf("download link fetched %d times, want one per attempt", linkCalls)
	}
	if !strings.Contains(err.Error(), "重试") {
		t.Fatalf("err = %v", err)
	}
}

// failingLinkServer serves a quark download-link API that counts calls and a
// broken data endpoint, so every attempt fails after fetching a fresh link.
func failingLinkServer(t *testing.T, calls *int) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/file/download"):
			*calls++
			fmt.Fprintf(w, `{"status":200,"code":0,"data":[{"download_url":"http://%s/data"}]}`, r.Host)
		case r.URL.Path == "/data":
			// 403 simulates an expired / rejected signed link.
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}
