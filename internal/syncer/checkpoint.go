// 断点续传检查点（方案 b）：一个文件传输失败/进程重启时，把「189 上传
// 会话 + 已接受分片 + 哈希中间态 + 洗码计划」持久化到数据目录；下次传输
// 同一文件时恢复续传，已接受分片不再作废。
//
// 生命周期：
//
//	首个分片被 189 接受 → 创建检查点（原子写）
//	每个分片被接受     → 更新检查点（连续前缀推进）
//	传输成功（Commit）  → 删除检查点
//	会话失效           → 删除检查点（回退全量重来，由调用方判断）
//	7 天未更新         → 启动时清理（源文件已变化/已完成的残留）
package syncer

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/JzeroM/189pic/internal/cas"
	"github.com/JzeroM/189pic/internal/wash"
)

const (
	checkpointDirName = "checkpoints"
	checkpointMaxAge  = 7 * 24 * time.Hour
)

// transferCheckpoint 是一个文件传输的断点状态。
type transferCheckpoint struct {
	SrcPath        string              `json:"src"`
	Size           int64               `json:"size"`
	SrcMtime       int64               `json:"mtime"`
	UploadFileID   string              `json:"uploadFileId"`
	SliceSize      int64               `json:"sliceSize"`
	WashPlan       *wash.Plan          `json:"washPlan,omitempty"` // 必须跨重试复用（时间戳尾变了已传分片全部作废）
	Accepted       int64               `json:"accepted"`           // 已被 189 接受的分片数（连续前缀 1..K）
	Hasher         *cas.HasherSnapshot `json:"hasher,omitempty"`   // 第 K 片边界的哈希状态
	SessionCreated int64               `json:"sessionCreated"`     // 会话创建时间（测量 189 会话有效期）
	Updated        int64               `json:"updated"`
}

// checkpointKey 以源路径+大小+修改时间唯一标识一个文件的传输：源文件一旦
// 变化（内容/大小/修改时间），键随之变化，旧检查点自然失效。
func checkpointKey(src string, size, mtime int64) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d", src, size, mtime)))
	return hex.EncodeToString(sum[:])
}

func checkpointPath(dir, key string) string {
	return filepath.Join(dir, checkpointDirName, key+".json")
}

// saveCheckpoint 原子写入（临时文件 + rename，避免半写状态被恢复）。
//
// 哈希快照的分片列表与哈希器共享底层数组，这里按 Done 截断成独立副本再
// 序列化。注意调用方在每接受一个分片后都会调用一次，而 JSON 必然包含
// 全量摘要（恢复时需要完整列表计算 sliceMd5），所以检查点文件随进度
// 增长到十几 KB 级 —— 相对每个分片 20 MiB 的上传量可以忽略。
func saveCheckpoint(dir, key string, cp *transferCheckpoint) error {
	if dir == "" || key == "" || cp == nil {
		return errors.New("检查点参数缺失")
	}
	cp.Updated = time.Now().Unix()
	if cp.Hasher != nil {
		// Trim 返回独立副本，不能覆盖回 cp.Hasher：否则下一次保存时
		// DigestPrefix 会把新推进的分片截回旧长度（进度永远停在第一次）。
		data := *cp
		data.Hasher = cp.Hasher.Trim()
		raw, err := json.Marshal(&data)
		if err != nil {
			return err
		}
		return writeCheckpointFile(dir, key, raw)
	}
	data, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	return writeCheckpointFile(dir, key, data)
}

// writeCheckpointFile 原子落盘（临时文件 + rename）。
func writeCheckpointFile(dir, key string, data []byte) error {
	d := filepath.Join(dir, checkpointDirName)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(d, key+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, checkpointPath(dir, key))
}

// loadCheckpoint returns (nil, nil) when no checkpoint exists.
func loadCheckpoint(dir, key string) (*transferCheckpoint, error) {
	if dir == "" || key == "" {
		return nil, nil
	}
	return loadCheckpointFile(checkpointPath(dir, key))
}

// loadCheckpointFile decodes one checkpoint file; a missing file is not an
// error (returns nil, nil).
func loadCheckpointFile(p string) (*transferCheckpoint, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var cp transferCheckpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

func removeCheckpoint(dir, key string) {
	if dir == "" || key == "" {
		return
	}
	_ = os.Remove(checkpointPath(dir, key))
}

// cleanupCheckpoints 移除超过 maxAge 未更新的检查点（源文件已变化、任务
// 已删除、或传输早已完成的残留），启动时调用。
func cleanupCheckpoints(dir string, maxAge time.Duration) {
	if dir == "" {
		return
	}
	d := filepath.Join(dir, checkpointDirName)
	entries, err := os.ReadDir(d)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge).Unix()
	for _, en := range entries {
		if en.IsDir() || filepath.Ext(en.Name()) != ".json" {
			continue
		}
		if info, err := en.Info(); err == nil && info.ModTime().Unix() < cutoff {
			_ = os.Remove(filepath.Join(d, en.Name()))
		}
	}
}
