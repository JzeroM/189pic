package syncer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/cloud189"
	"github.com/JzeroM/189pic/internal/logx"
	"github.com/JzeroM/189pic/internal/quark"
	"github.com/JzeroM/189pic/internal/wash"
)

// 断点落在「末片不满」处：连续推进到最后一个不满分片后失败，续传时必须能
// 接受这个不在整片边界的快照（尾片已 Finalize 计入摘要），且提交摘要与
// 全量直算完全一致。
func TestStreamTransferResumeAtShortTail(t *testing.T) {
	const sliceSize = int64(64 * 1024)
	// 源 3 整片 + 777 字节；洗码尾 4096 字节 → 最终 4 整片 + 873 字节
	payload := make([]byte, 3*sliceSize+777)
	for i := range payload {
		payload[i] = byte(i*7 + 11)
	}
	fx, srv := newStreamFixture(t, payload, false)
	fx.acceptSlice = sliceSize
	q := quark.New(quark.Options{Cookie: "a=b"})
	q.SetTestBase(srv.URL)
	c := cloud189.New(cloud189.Options{Token: &cloud189.Token{SessionKey: "S", SessionSecret: "0123456789abcdef"}})
	c.SetTestBase(srv.URL, srv.URL, srv.URL, srv.URL)
	logs, _ := logx.New("")
	dataDir := t.TempDir()
	e := &Engine{logs: logs, dataDir: dataDir}
	ar := &ActiveRun{JobName: "t"}
	f := sourceFile{
		entry: quark.Entry{FID: "FID", Name: "movie.mkv", Size: int64(len(payload))},
		src:   "/s/movie.mkv",
	}
	washPlan, err := wash.NewPlan(int64(len(payload)), "movie.mkv", 1, 4096, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := cas.NewHasher(sliceSize)
	if _, err := want.Write(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := want.Write(washPlan.Tail); err != nil {
		t.Fatal(err)
	}

	// 最后一个分片（不满）持久失败 → 前 4 片全部接受，检查点推进到 P-1
	total := int(cas.ExpectedParts(washPlan.FinalSize, sliceSize))
	if total < 2 {
		t.Fatalf("test needs several parts, got %d", total)
	}
	fx.mu.Lock()
	fx.failPutPart = map[int]int{total: 99}
	fx.mu.Unlock()
	if _, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil); err == nil {
		t.Fatal("first attempt must fail on the last (short) part")
	}

	key := checkpointKey(f.src, f.entry.Size, f.entry.Modified.UnixMilli())
	cp, err := loadCheckpoint(dataDir, key)
	if err != nil || cp == nil {
		t.Fatalf("checkpoint missing: %+v %v", cp, err)
	}
	if cp.Accepted != int64(total-1) {
		t.Fatalf("checkpoint accepted = %d, want %d", cp.Accepted, total-1)
	}
	// 快照覆盖了前 total-1 片（可能含不满尾片），必须能恢复
	h := cas.NewHasher(cp.SliceSize)
	if err := h.Restore(cp.Hasher); err != nil {
		t.Fatalf("restore checkpoint at short tail: %v", err)
	}

	// 续传：只补最后一片
	fx.mu.Lock()
	fx.failPutPart = map[int]int{}
	fx.mu.Unlock()
	fx.mu.Lock()
	initsBefore := len(fx.initSizes)
	fx.mu.Unlock()
	res, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil)
	if err != nil {
		t.Fatalf("resume at short tail: %v", err)
	}
	fx.mu.Lock()
	initsAfter := len(fx.initSizes)
	fx.mu.Unlock()
	if initsAfter != initsBefore {
		t.Fatalf("resume must not re-init: %d → %d", initsBefore, initsAfter)
	}
	if !strings.EqualFold(res.Hashes.MD5, want.Hashes().MD5) {
		t.Fatalf("file md5 = %s, want %s", res.Hashes.MD5, want.Hashes().MD5)
	}
	if !strings.EqualFold(res.Hashes.SliceMD5, want.Hashes().SliceMD5) {
		t.Fatalf("slice md5 = %s, want %s", res.Hashes.SliceMD5, want.Hashes().SliceMD5)
	}
	if cp2, _ := loadCheckpoint(dataDir, key); cp2 != nil {
		t.Fatal("checkpoint must be removed after success")
	}
}
