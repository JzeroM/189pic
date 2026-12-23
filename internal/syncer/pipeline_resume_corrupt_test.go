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

// logText 把环形缓冲里的日志拍平成文本（断言关键字用）。
func logText(h *logx.Hub) string {
	entries, _ := h.Entries(0, 0, 2000)
	var b strings.Builder
	for _, en := range entries {
		b.WriteString(en.Message)
		b.WriteByte('\n')
	}
	return b.String()
}

// 损坏/自相矛盾的检查点必须被丢弃并拒绝续传（回退全量，正确性优先）：
//
//	场景 A：hasher 快照与分片大小不符（Restore 失败）
//	场景 B：已接受分片数超过哈希覆盖范围（不变式检查）
//	两种情况下检查点都应被删除，下一次调用走全新会话并成功。
func TestStreamTransferResumeCorruptCheckpoint(t *testing.T) {
	const sliceSize = int64(64 * 1024)
	payload := make([]byte, 3*sliceSize+777)
	for i := range payload {
		payload[i] = byte(i*13 + 5)
	}

	cases := []struct {
		name    string
		corrupt func(cp *transferCheckpoint)
	}{
		{
			name: "hash-snapshot-mismatch",
			corrupt: func(cp *transferCheckpoint) {
				// 快照声称完成了 3 片，但 written 只有 1 片
				cp.Hasher.Done = 3
				cp.Hasher.SliceMD5s = []string{"A", "B", "C"}
				cp.Hasher.SliceB64s = []string{"a", "b", "c"}
				cp.Hasher.Written = sliceSize
			},
		},
		{
			name: "accepted-beyond-hashed",
			corrupt: func(cp *transferCheckpoint) {
				// 哈希只覆盖 1 片，却声称已接受 3 片
				cp.Accepted = 3
				cp.Hasher = func() *cas.HasherSnapshot {
					h := cas.NewHasher(sliceSize)
					if _, err := h.Write(payload[:sliceSize]); err != nil {
						t.Fatal(err)
					}
					return h.Snapshot()
				}()
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx, srv := newStreamFixture(t, payload, false)
			fx.acceptSlice = sliceSize
			fx.failPutPart = map[int]int{2: 3} // 第一次：第 2 片失败，留下检查点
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

			if _, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil); err == nil {
				t.Fatal("first attempt must fail")
			}
			key := checkpointKey(f.src, f.entry.Size, f.entry.Modified.UnixMilli())
			cp, err := loadCheckpoint(dataDir, key)
			if err != nil || cp == nil {
				t.Fatalf("checkpoint missing: %+v %v", cp, err)
			}

			// 破坏检查点后重新落盘
			tc.corrupt(cp)
			if err := saveCheckpoint(dataDir, key, cp); err != nil {
				t.Fatal(err)
			}

			// 续传必须被拒绝（返回错误），且检查点被丢弃
			if _, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil); err == nil {
				t.Fatal("corrupt checkpoint must not resume silently")
			}
			if cp2, _ := loadCheckpoint(dataDir, key); cp2 != nil {
				t.Fatal("corrupt checkpoint must be removed")
			}
			if !strings.Contains(logText(logs), "丢弃检查点") {
				t.Fatalf("expected a discard log line, got:\n%s", logText(logs))
			}

			// 之后的下一次调用全新开始并成功
			fx.mu.Lock()
			fx.failPutPart = map[int]int{}
			fx.mu.Unlock()
			res, err := e.streamTransferOrdered(context.Background(), ar, q, c, f, "-11", sliceSize, 1, 1, washPlan, nil)
			if err != nil {
				t.Fatalf("fresh retry after discard: %v", err)
			}
			want := cas.NewHasher(sliceSize)
			if _, err := want.Write(payload); err != nil {
				t.Fatal(err)
			}
			if _, err := want.Write(washPlan.Tail); err != nil {
				t.Fatal(err)
			}
			if !strings.EqualFold(res.Hashes.MD5, want.Hashes().MD5) {
				t.Fatalf("digest after fresh retry = %s, want %s", res.Hashes.MD5, want.Hashes().MD5)
			}
			if cp3, _ := loadCheckpoint(dataDir, key); cp3 != nil {
				t.Fatal("checkpoint must be removed after success")
			}
		})
	}
}
