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

// 断点续传（方案 b）的端到端验收：
//
//	第 1 次调用：第 2 分片 PUT 注入 500 → 传输失败，检查点记录已接受分片
//	第 2 次调用：恢复会话续传（不重新 initMultiUpload），补传缺失分片
//	             → Commit 摘要与「全量一次算完」完全一致，检查点删除
//	会话失效场景：续传时所有分片 PUT 全部失败 → 检查点被丢弃 →
//	             第三次全新开始（initMultiUpload 再次调用）→ 成功
func TestStreamTransferResume(t *testing.T) {
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 3*sliceSize+777)
	for i := range payload {
		payload[i] = byte(i*13 + 5)
	}
	fx, srv := newStreamFixture(t, payload, false)
	fx.acceptSlice = sliceSize
	fx.failPutPart = map[int]int{2: 3} // 第 2 分片 3 次重试全失败 → 第一次尝试失败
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
	// 洗码计划只算一次、两次调用共用（跨重试复用是断点续传的前提）
	washPlan, err := wash.NewPlan(int64(len(payload)), "movie.mkv", 1, 4096, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// 期望摘要：全量直算（源 + 洗码尾）
	hExp := cas.NewHasher(sliceSize)
	if _, err := hExp.Write(payload); err != nil {
		t.Fatal(err)
	}
	if _, err := hExp.Write(washPlan.Tail); err != nil {
		t.Fatal(err)
	}
	want := hExp.Hashes()

	// ---- 第一次：在第 2 分片失败 ----
	if _, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil); err == nil {
		t.Fatal("first attempt must fail at the injected part-2 PUT")
	}
	key := checkpointKey(f.src, f.entry.Size, f.entry.Modified.UnixMilli())
	cp, err := loadCheckpoint(dataDir, key)
	if err != nil {
		t.Fatal(err)
	}
	if cp == nil {
		t.Fatal("checkpoint must exist after the failed attempt")
	}
	if cp.Accepted != 1 {
		t.Fatalf("checkpoint accepted = %d, want 1 (only part 1 was accepted)", cp.Accepted)
	}
	if cp.UploadFileID == "" || cp.WashPlan == nil || len(cp.Hasher.FileMD5State) == 0 {
		t.Fatalf("checkpoint incomplete: uploadFileId=%q washPlan=%v hasherState=%d",
			cp.UploadFileID, cp.WashPlan != nil, len(cp.Hasher.FileMD5State))
	}

	// ---- 第二次：断点续传成功 ----
	fx.mu.Lock()
	initsBefore := len(fx.initSizes)
	fx.mu.Unlock()
	res2, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	// 不重新 initMultiUpload（会话复用 = 断点续传的核心证据）
	fx.mu.Lock()
	initsAfter := len(fx.initSizes)
	fx.mu.Unlock()
	if initsAfter != initsBefore {
		t.Fatalf("resume must not re-init: initMultiUpload %d → %d", initsBefore, initsAfter)
	}
	// Commit 摘要与全量直算一致（洗码计划复用 + 哈希中间态恢复的正确性）
	if len(fx.commitMD5s) != 1 || len(fx.commitSlice) != 1 {
		t.Fatalf("commits = %d", len(fx.commitMD5s))
	}
	if !strings.EqualFold(fx.commitMD5s[0], want.MD5) {
		t.Fatalf("commit fileMd5 = %s, want %s", fx.commitMD5s[0], want.MD5)
	}
	if !strings.EqualFold(fx.commitSlice[0], want.SliceMD5) {
		t.Fatalf("commit sliceMd5 = %s, want %s", fx.commitSlice[0], want.SliceMD5)
	}
	if res2.Hashes.MD5 != want.MD5 || res2.Hashes.SliceMD5 != want.SliceMD5 {
		t.Fatalf("resumed digests mismatch: got %s/%s", res2.Hashes.MD5, res2.Hashes.SliceMD5)
	}
	if len(res2.Hashes.SliceMD5s) != len(want.SliceMD5s) {
		t.Fatalf("slice digest count = %d, want %d", len(res2.Hashes.SliceMD5s), len(want.SliceMD5s))
	}
	for i := range want.SliceMD5s {
		if res2.Hashes.SliceMD5s[i] != want.SliceMD5s[i] {
			t.Fatalf("slice %d digest mismatch: %s vs %s", i+1, res2.Hashes.SliceMD5s[i], want.SliceMD5s[i])
		}
	}
	// 成功后检查点删除
	if cp2, _ := loadCheckpoint(dataDir, key); cp2 != nil {
		t.Fatal("checkpoint must be removed after success")
	}
}

// 会话失效兜底：续传时所有分片 PUT 全部失败 → 检查点被丢弃 → 第三次
// 全新开始（initMultiUpload 再次调用）→ 成功。正确性永不妥协。
func TestStreamTransferResumeSessionExpired(t *testing.T) {
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 3*sliceSize+777)
	for i := range payload {
		payload[i] = byte(i*13 + 5)
	}
	fx, srv := newStreamFixture(t, payload, false)
	fx.acceptSlice = sliceSize
	fx.failPutPart = map[int]int{2: 3} // 第 2 分片 3 次重试全失败 → 第一次尝试失败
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

	// 第一次：失败（检查点 accepted=1）
	if _, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil); err == nil {
		t.Fatal("first attempt must fail")
	}
	key := checkpointKey(f.src, f.entry.Size, f.entry.Modified.UnixMilli())
	cp0, _ := loadCheckpoint(dataDir, key)
	if cp0 == nil || cp0.Accepted != 1 {
		t.Fatalf("checkpoint after first attempt = %+v", cp0)
	}
	// beginUpload 会探测多个分片尺寸（每次被拒都算一次 init），所以断言
	// 「续传时没有新增 init」而不是绝对次数。
	fx.mu.Lock()
	initsAfterFirst := len(fx.initSizes)
	fx.mu.Unlock()
	// 会话失效模拟：续传要补的分片（2..N）全部持久失败（内部 3 次重试也失败）
	fx.mu.Lock()
	for p := int(cp0.Accepted) + 1; p <= int(cas.ExpectedParts(int64(len(payload)), sliceSize)); p++ {
		fx.failPutPart[p] = 99
	}
	fx.mu.Unlock()

	// 第二次：续传时全部 PUT 失败（会话失效）→ 检查点被丢弃
	if _, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil); err == nil {
		t.Fatal("second attempt must fail (all part PUTs injected to fail)")
	}
	fx.mu.Lock()
	initsAfterSecond := len(fx.initSizes)
	fx.mu.Unlock()
	if initsAfterSecond != initsAfterFirst {
		t.Fatalf("resume must not re-init: initMultiUpload %d → %d", initsAfterFirst, initsAfterSecond)
	}
	if cp, _ := loadCheckpoint(dataDir, key); cp != nil {
		t.Fatal("checkpoint must be discarded when the resumed session expires")
	}

	// 第三次：全新开始成功（撤销注入，模拟会话重新建立后一切正常）
	fx.mu.Lock()
	fx.failPutPart = map[int]int{}
	fx.mu.Unlock()
	if _, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil); err != nil {
		t.Fatalf("third attempt (fresh) must succeed: %v", err)
	}
	// 全新开始确实重新 init 了
	fx.mu.Lock()
	initsAfterThird := len(fx.initSizes)
	fx.mu.Unlock()
	if initsAfterThird <= initsAfterSecond {
		t.Fatalf("fresh attempt must re-init: initMultiUpload stayed at %d", initsAfterThird)
	}
	if cp, _ := loadCheckpoint(dataDir, key); cp != nil {
		t.Fatal("checkpoint must be removed after success")
	}
}
