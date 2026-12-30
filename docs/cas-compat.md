# 分片策略与 `.cas` 兼容

## 分片大小

| 分片大小 | 最多片数 | 可覆盖文件大小 |
| --- | --- | --- |
| 10 MiB | 999 | ≤ 9.7559 GiB |
| 20 MiB | 999 | ≤ 19.9825 GiB |
| ≥ 50 MiB（10 MiB 的整数倍） | 1999 | 更大文件 |

公式（`cas.SliceSize`，与上游 OpenList 的 `torrent.CASSliceSize` 逐字一致）：

```
size ≤ 999 × 10 MiB          → 10 MiB
size ≤ 999 × 20 MiB          → 20 MiB
size > 999 × 20 MiB          → max(ceil(size / 1999 / 10 MiB), 5) × 10 MiB
```

第三档是按 1999 片上限向上取整的结果（下限 5 × 10 MiB）。例如 19.53 GiB → `ceil(19.53 GiB / 1999 / 10 MiB) = 2`，钳为 5 → 50 MiB（416 片）。

## 服务端拒绝公式值时：自动探测阶梯

189 的 `InvalidPartSize` 校验不只由片数决定（例如 19.53 GiB 使用公式值 50 MiB 仍可能被拒）。`initMultiUpload` 被拒时按以下顺序自动重试，取服务端真正接受的值并写入 `.cas` 的 `slice_size`：

```
20 MiB → 公式值 → 60 → 70 → 80 → 100 → 200 → 400 → 800 → 1600 MiB
```

- 20 MiB 优先：19.53 GiB 用 20 MiB 恰好 1000 片（合法），比公式跳到的 50 MiB 更可能被接受；
- 每个候选都校验 `ceil(size / cand) ≤ 1999`，超限自动剔除；
- 阶梯由 `cas.SliceSizeCandidates` 定义，可用 `Q2T_SLICE_SIZE_MB`（逗号分隔，如 `20,50,100`）覆盖，或用 `Q2T_SLICE_SIZE`（字节）固定单一值。

`slice_size` 必须写入 `.cas`：分片大小改变会改变尾片长度与 `slice_md5s`，恢复端若按公式反推且公式值被拒/与实测不一致，就会失配。

## `.cas` 格式

文件本体是下列 JSON 的 base64（无换行），标准五字段旧解析器可读：

```json
{
  "name": "movie.mkv",
  "size": 10478655095,
  "md5": "....",
  "sliceMd5": "....",
  "slice_md5s": ["....", "...."],
  "slice_size": 52428800,
  "wash": "ts-append:v1",
  "cloud": "189",
  "create_time": "1766220000"
}
```

- `name/size/md5/sliceMd5/create_time`：兼容基底；
- `slice_md5s`（逐片 MD5 列表）、`slice_size`、`cloud`：扩展字段，上游新版 `DecodeCAS` 会读取；
- `wash`（开启传输洗码时写入 `"ts-append:v1"`）：仅标记，未知字段的旧解析器会忽略；此时 `size/md5/sliceMd5/slice_md5s` 均描述洗码后的文件（`size = 源文件大小 + 尾巴字节数`）。

## 用 OpenList-CAS / 上游 OpenList 恢复

上游恢复时**不读** `slice_size`，按文件大小反推分片（`CASSliceSize`）。本项目优先采用上传时实测被接受的分片值（正常情况即公式值，被拒时可能是 20 MiB 等阶梯值）：

| 文件大小 | 本项目默认（公式被接受时） | 上游公式 | 用上游/魔改版恢复 |
| --- | --- | --- | --- |
| ≤ 9.7559 GiB | 10 MiB | 10 MiB | ✅ 兼容 |
| 9.7559 ~ 19.9825 GiB | 20 MiB | 20 MiB | ✅ 兼容 |
| > 19.9825 GiB | `max(ceil(size/1999/10 MiB),5)×10 MiB` | 同左 | ✅ 公式一致；若本项目靠阶梯探测采用了不同值，则需下方补丁 |

### 一行补丁

打在上游 / OpenList-CAS 的 `drivers/189pc/seed_rapid.go`，让恢复优先使用载荷里的 `slice_size`，打上后三档全兼容：

```go
// RapidUploadByHashes 内，把
obj, err := d.rapidUploadByCAS(..., torrent.CASSliceSize(req.Size), overwrite)
// 改为
sliceSize := req.SliceSize
if sliceSize <= 0 { sliceSize = torrent.CASSliceSize(req.Size) }
obj, err := d.rapidUploadByCAS(..., sliceSize, overwrite)
```

（`rapidUploadByCAS` 本身优先使用传入的分片大小，请求结构 `SeedRapidUploadRequest.SliceSize` 也已携带该值，只需别无视它。）

> `.cas` 只保存秒传特征，不保存文件数据。云端数据被清理或风控后可能无法恢复；请勿把 `.cas` 当作唯一备份。

## 还原协议注意

天翼秒传还原的 `initMultiUpload` 请求不能携带 `lazyCheck=1`，否则服务端会跳过已有哈希数据检查并返回 `fileDataExists=0`，被误判为资源已和谐。还原初始化只应发送 `parentFolderId`、`fileName`、`fileSize`、`fileMd5`、`sliceSize`、`sliceMd5`；提交仅发送 `uploadFileId`、`isLog`、`opertype`。升级后首次启动会自动清理旧版本因该问题产生的错误 `blocked` 记录并重新触发整理，真正无数据的资源会在下次播放时重新归档。
