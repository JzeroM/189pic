# 189pic · Quark2Tianyi CAS

[![CI](https://github.com/JzeroM/189pic/actions/workflows/ci.yml/badge.svg)](https://github.com/JzeroM/189pic/actions/workflows/ci.yml)
[![Release](https://github.com/JzeroM/189pic/actions/workflows/release.yml/badge.svg)](https://github.com/JzeroM/189pic/actions/workflows/release.yml)
[![Docker Pulls](https://img.shields.io/docker/pulls/miuior/189pic)](https://hub.docker.com/r/miuior/189pic)
[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)

支持 **linux/amd64** 与 **linux/arm64**，镜像地址：`miuior/189pic`。

把**夸克网盘**里的视频自动搬运到**天翼云盘（个人云）**，上传完成后生成 `.cas` 元数据文件，删除天翼侧上传的实体文件和夸克侧源文件，目标目录最终只保留 `.cas`。

单 Go 二进制，内置 Web 控制台，支持自定义目录、定时任务、增量跳过、Docker 部署。

> 本项目参考了 [OpenList-CAS](https://github.com/GitYuA/OpenList-CAS) 的 CAS 工作流和 [taosync-cas](https://github.com/JzeroM/taosync-cas) 的同步任务思路，但不依赖 OpenList / taosync，独立运行。

---

## 工作流程（纯流式）

```
夸克源目录              本机（内存流水线，不落盘）           天翼目标目录
──────────            ─────────────────────────           ────────────
视频文件 ──分片下载──▶ 按序哈希（MD5/逐片MD5）──分片就绪即传──▶ 实体视频文件
                      （下载与上传并行，速度同时显示）            │
                                              生成并上传 ──▶ movie.mkv.cas
                                              删除实体 ────▶ 只留 .cas
视频文件 ◀── 删除 ─────────────────────────────────────────┘
```

1. 递归扫描夸克源目录，只挑视频扩展名（目录树原样镜像）；
2. 流式传输：N 路并发下载分片 → 内存中按序哈希 → 分片哈希一产出立刻分片上传天翼；云端已有相同数据时命中秒传、跳过上传；
3. 全部完成后 commit，哈希即 CAS 所需的 MD5/逐片 MD5；
4. 在目标目录生成 `文件名.cas`（base64 JSON，几 KB）；
5. 永久删除刚上传的天翼实体文件（含回收站），只留 `.cas`；
6. 删除夸克源文件（含回收站清理，释放配额）。

> 流式模式不落盘：下载中断或失败会自动重试（分片级 3 次、文件级 3 次），全部失败则该文件报错跳过，下次运行重新完整传输（无断点续传）。

---

## 功能

- **夸克 Cookie 登录**：粘贴网页版 Cookie 即可，无需开发者账号；
- **天翼密码登录**：内置登录、会话保活，验证码会话在「取图 → 提交」之间保持一致，不会因重新生成登录参数导致验证码始终错误；
- **天翼扫码登录**：网页直接展示二维码，手机天翼云盘 App 扫码确认即可，无需输入密码；
- **自定义目录同步**：每个任务独立配置夸克源目录、天翼目标目录，保留子目录结构；
- **仅视频文件**：默认扩展名白名单，可按任务修改；
- **两种自动同步模式**：
  - **间隔调用**：每隔 N 分钟同步一次；间隔填 **0 = 全天 24 小时不间断监控目录新资源并同步**；
  - **定时**：标准 cron 表达式（支持 5 段和 6 段）；
  - 任何模式下都可随时「立即运行」；
- **增量与防重复**：本地记录 + 目标目录 `.cas` 检测，重复文件不会重复下载；
- **实时进度**：Web 控制台查看当前文件、百分比、成功/跳过/失败计数、逐条日志；下载与上传均显示**所有并发连接合计的瞬时速度**、已传字节数、当前阶段（下载/哈希/上传/CAS）与剩余时间估算；
- **停止即暂停**：点「停止」会取消本次运行并**暂停该任务的全部自动触发**（间隔/监控/定时），不再"停了还自动跑"；点「立即运行」恢复调度；
- **三态按钮**：立即运行（空闲）/ 停止（运行中）/ 续传（有未完成文件）；「续传」只补未完成文件且不恢复调度；停止后任务卡片持续显示已传进度；
- **删除即清理**：删除任务会连带清理其断点文件、同步记录与运行记录，删除后不可续传；运行中禁止编辑/删除任务（需先停止）；
- **失败可控**：单文件失败不影响其他文件，源文件只在整条链路成功后删除；
- **多线程分段下载**：大文件自动用 4 路并发 Range 下载（夸克 CDN 按连接限速，单连接会很慢），并发数与分段大小可在**网页设置**中调节，也支持环境变量强制覆盖；
- **纯流式传输（无落盘）**：下载与上传并行流水线——分片下载到内存、按序哈希、分片一就绪立刻上传天翼；总耗时 ≈ max(下载, 上传)，磁盘零占用；失败自动重试（分片级 3 次 + 文件级 3 次），无断点续传（流式不落盘的取舍）；
- **⚡ 秒传标记**：命中天翼秒传（云端已有相同内容）时明确显示「⚡ 秒传」徽标，与"速度为 0"区分开；日志记录与「已生成 CAS」成对出现——秒传只免传输，不免 CAS 生成；
- **速度区**：进度条旁常驻显示 `⬇ 下载 x/s` / `⬆ 上传 x/s`（所有并发连接合计），运行日志每 15 秒输出下载/上传进度行；
- **单二进制 + Docker**：SQLite 持久化，无需外部数据库。

---

## 关于 InvalidPartSize（本项目的关键修复）

天翼 189 上传接口对分片数量/分片大小有硬性限制：

| 分片大小 | 最多片数 | 可覆盖文件大小 |
| --- | --- | --- |
| 10 MiB | 999 | ≤ 9.7559 GiB |
| ≥ 50 MiB（10 MiB 的整数倍） | 1999 | 更大文件 |

OpenList-CAS 沿用的上游实现中，文件刚超过 `999 × 10 MiB` 时会切到 **20 MiB** 分片。天翼服务端不接受 20 MiB 分片，于是 `initMultiUpload` 直接返回：

```
code: InvalidPartSize, msg: ... invalid part Size
```

9.5 GiB 能传、9.8 GiB 必失败，正是卡在这个阈值上。

本项目的分片策略：

```
size ≤ 999 × 10 MiB          → 10 MiB
size > 999 × 10 MiB          → 从 50 MiB 起，按 10 MiB 倍数递增，保证 ≤ 1999 片
```

同时，生成的 `.cas` 在标准五字段之外增加了 **`slice_size`** 字段，恢复时不需要再根据文件大小反推分片大小。测试覆盖了 9.759 GiB、9.8 GiB、200 GiB 等边界（见 `internal/cas/cas_test.go`）。仍可通过环境变量 `Q2T_SLICE_SIZE`（字节）临时覆盖分片大小，便于排查。

`.cas` 内容示例（解码后，字段 key 与上游 OpenList 的 x-cas 扩展逐字一致）：

```json
{
  "name": "movie.mkv",
  "size": 10478655095,
  "md5": "....",
  "sliceMd5": "....",
  "slice_md5s": ["....", "...."],
  "slice_size": 52428800,
  "cloud": "189",
  "create_time": "1766220000"
}
```

五字段（`name/size/md5/sliceMd5/create_time`）为兼容基底，任何旧解析器都能读；`slice_md5s`（逐片 MD5 列表）、`slice_size`、`cloud` 为扩展字段，上游 OpenList 新版的 `DecodeCAS` 会完整读取。

文件本体是上述 JSON 的 base64（无换行）。标准五字段的旧 CAS 仍可被解析。

> 注意：`.cas` 只保存秒传特征，不保存文件数据。云端数据被清理或风控后可能无法恢复；请勿把 `.cas` 当作唯一备份。

### 用 OpenList-CAS / 上游 OpenList 恢复的兼容性

上游（含 OpenList-CAS 魔改版）恢复时**不读** `slice_size`，按文件大小反推分片（`CASSliceSize`），且其 9.76~19.5 GiB 档用 20 MiB——服务端不接受（就是本项目修掉的 `InvalidPartSize`）。对照矩阵：

| 文件大小 | 本项目生成 | 上游公式 | 用上游/魔改版恢复 |
| --- | --- | --- | --- |
| ≤ 9.76 GiB | 10 MiB | 10 MiB | ✅ 兼容 |
| 9.76 ~ 19.5 GiB | 50 MiB | 20 MiB | ❌ 主路径失配（其旧式整文件 MD5 兜底可能救回） |
| > 19.5 GiB | 50 MiB 起 | 50 MiB 起 | ✅ 兼容 |

**一行补丁**（打在上游/OpenList-CAS 的 `drivers/189pc/seed_rapid.go`，让恢复优先使用载荷里的 `slice_size`，打上后三档全兼容）：

```go
// RapidUploadByHashes 内，把
obj, err := d.rapidUploadByCAS(..., torrent.CASSliceSize(req.Size), overwrite)
// 改为
sliceSize := req.SliceSize
if sliceSize <= 0 { sliceSize = torrent.CASSliceSize(req.Size) }
obj, err := d.rapidUploadByCAS(..., sliceSize, overwrite)
```

（`rapidUploadByCAS` 本身就"优先使用传入的分片大小"，请求结构 `SeedRapidUploadRequest.SliceSize` 也已携带该值，只需别无视它。）

---

## 快速开始（Docker，推荐）

```yaml
services:
  189pic:
    image: miuior/189pic:latest   # 双架构镜像，也可 build: . 本地构建
    build: .
    container_name: 189pic
    restart: unless-stopped
    ports:
      - "8023:8023"
    volumes:
      - ./data:/data
    environment:
      - TZ=Asia/Shanghai
      - ADMIN_PASSWORD=admin
```

```bash
docker compose up -d
```

或直接拉取运行：

```bash
docker run -d --restart unless-stopped \
  -p 8023:8023 \
  -v "$PWD/data:/data" \
  -e TZ=Asia/Shanghai \
  -e ADMIN_PASSWORD=admin \
  --name 189pic \
  miuior/189pic:latest
```

打开 `http://服务器IP:8023`，默认账号无用户名，密码为 `ADMIN_PASSWORD`（默认 `admin`，首次登录后请立即修改）。

### 直接运行

```bash
# 需要 Go 1.26+
git clone https://github.com/JzeroM/189pic.git
cd 189pic
CGO_ENABLED=0 go build -o q2tcas .
DATA_DIR=./data PORT=8023 ./q2tcas
```

### 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DATA_DIR` | `./data` | 数据库、日志、默认临时目录 |
| `PORT` | `8023` | Web 端口 |
| `ADMIN_PASSWORD` | `admin` | 仅首次初始化时写入数据库 |
| `TZ` | 系统时区 | 定时任务使用的时区 |
| `Q2T_SLICE_SIZE` | 空 | 强制覆盖上传分片大小（字节），排障用 |
| `Q2T_DL_CONCURRENCY` | 网页设置→`4` | 下载并发连接数（1~16），优先于网页设置 |
| `Q2T_STREAM_WINDOW` | `4` | 流式内存窗口（在途分片数，内存 ≈ 窗口 × 分片大小） |
| `Q2T_STALL_TIMEOUT` | `60` | 传输停滞多少秒后中止重试 |

数据目录结构：

```
data/
├── data.db          # SQLite：账号、任务、运行记录、已完成清单
├── logs/            # 按天切割的运行日志
└── tmp/             # 下载临时文件（自动清理）
```

> 临时目录至少要能放得下单个最大的视频文件；可在「设置 → 存储与格式」中改到其他磁盘。

---

## 使用步骤

### 1. 配置夸克

1. 浏览器打开并登录 <https://pan.quark.cn>；
2. F12 → Network，随便点一个请求，复制完整 Cookie（需包含 `__puus`）；
3. 粘贴到「设置 → 夸克网盘」，点「测试连接」。

Cookie 会随请求自动更新 `__puus`。失效后重新粘贴即可。

### 2. 登录天翼

在「设置 → 天翼云盘（个人云）」有两种方式：

- **密码登录**：填入手机号/邮箱和密码，点「密码登录」。若服务端要求验证码，界面会弹出黄色验证码输入框（含图片），输入后再次点击「密码登录」即可；验证码与登录会话严格绑定，输错会自动刷新图片和输入框。
- **扫码登录**：点「扫码登录」，用天翼云盘 App 扫描弹窗中的二维码，并在手机上确认。二维码过期可点「刷新二维码」。

登录态会持久化，并每 3 分钟保活一次。

### 3. 新建同步任务

- **夸克源目录**：如 `/影视/电影`；
- **天翼目标目录**：如 `/Quark归档`；
  源和目标目录**必须已存在**（可以是空目录）；不存在的目录在选择/输入时就会红字提示「目录不存在」，不用等保存；源目录下的子目录同步时会自动镜像创建；
- **视频扩展名**：默认 `mp4,mkv,avi,ts,m2ts,rmvb...`，填 `*` 表示全部文件；
- **运行方式**：
  - 间隔调用：填间隔分钟数，`0` 表示全天不间断监控目录中的新资源并立即同步；
  - 定时（cron）：如 `0 */6 * * *`（每 6 小时）；
- **完成后删除夸克源文件**：默认开启；
- **目标已有同名 `.cas` 时跳过**：默认开启，避免重复下载。

保存后点「立即运行」验证一次，之后交给定时任务即可。

> 下载并发/分段大小的优先级：环境变量 > 网页设置 > 默认值（4 / 10 MiB）。网页设置保存后立即生效，无需重启。

### 4. 查看结果

- 「概览」看当前进度、容量、最近运行；
- 「运行记录」点开任意一次运行，可看每个文件的结果和实时日志；
- 天翼目标目录里应只剩 `xxx.mp4.cas` 这样的文件。

「重置记录」会清空该任务的完成清单（不删除云端文件），下次运行会重新扫描，目标已有 `.cas` 的文件仍会按选项跳过。

---

## 发布与镜像

- GitHub Actions 的 `Release` 工作流在推送 `v*` 标签时构建并推送多架构镜像；
- 需要的仓库 Secrets：`DOCKERHUB_USERNAME=miuior`、`DOCKERHUB_TOKEN`（Docker Hub Read & Write PAT）；
- 镜像标签：`latest`、`v0.1.0`、`sha-<短提交>`；
- 未配置 Secrets 时发布步骤会自动跳过，配置后重新运行该工作流即可。

```bash
docker pull miuior/189pic:latest
```

## 开发

```bash
go test ./...        # 全部单元测试
go vet ./...
go build -o q2tcas .
```

模块划分（低耦合，方便独立演进）：

```
internal/cas        CAS 编解码、分片策略、MD5/分片 MD5 计算
internal/cloud189   天翼个人云：登录、签名、列目录、分片上传、删除、容量
internal/quark      夸克：Cookie 请求、列目录、下载链接、删除/清理回收站
internal/store      SQLite：配置、任务、运行、文件完成记录
internal/logx       内存日志环 + 文件日志
internal/syncer     同步引擎：扫描、下载、上传、CAS、删除、调度
internal/web        HTTP API + 内嵌 Web 控制台
```

测试覆盖：CAS 分片边界与摘要算法、189 签名/AES 加密、密码登录验证码会话复用、扫码登录状态机、Cookie 合并、任务/运行/完成记录 CRUD、扩展名过滤、会话签名等。

---

## 常见问题

**夸克 Cookie 多久失效？**
网页端登录态一般能维持较久；程序会自动回写刷新后的 `__puus`。如果日志出现夸克接口 401，重新复制 Cookie 保存即可。

**天翼提示需要验证码 / 一直登录失败？**
两个已知问题已在 v0.1.1 / v0.1.2 修复：

1. v0.1.1 修复“取验证码 → 提交”之间重建登录参数导致验证码必然失效的问题；
2. v0.1.2 修复扫码/密码登录成功后解析会话报 `invalid character '<'` 的问题（189 的 `getSessionForPC.action` 返回 XML，现已兼容 XML/JSON），同时提交阶段才要求验证码时也会正确弹出验证码图片和输入框。

若仍失败，优先使用「扫码登录」，或把页面提示与 `data/logs` 中对应时间段的日志发我定位。

**为什么还要本地临时文件？**
189 秒传需要整文件 MD5 和分片 MD5，必须先完整读一遍文件。程序边下载边算哈希，落盘后立即上传并删除临时文件。若磁盘不足，可把临时目录指到大容量磁盘。

**删除夸克源文件后还能找回吗？**
程序删除时会同时清理回收站，属于永久删除。请先小范围试运行，确认流程无误再开启大批量任务。

**能恢复 `.cas` 吗？**
本项目专注「复制 + 生成 CAS + 删除源文件」，不内置恢复入口。恢复可继续使用 OpenList-CAS；超过 9.7559 GiB 的文件请使用支持 `slice_size` 的版本。

**流式传输是怎么工作的？还会占用磁盘吗？**
不落盘。文件按 10 MiB（超大文件 50 MiB）分片流水处理：并发下载分片到内存 → 严格按序喂给哈希器（保证 CAS 摘要与顺序下载一致）→ 每个分片哈希一产出立刻上传，下载与上传时间重叠。内存占用 ≈ `Q2T_STREAM_WINDOW` × 分片大小（默认约 40 MiB，可在环境变量调）。代价：失败重试从头传（无断点续传）。

**传输速度很慢怎么办？**
夸克 CDN 对单个 TCP 连接限速（常见 100 KiB/s 左右），v0.1.5 起大文件自动用 4 路并发分段下载提速。若仍不理想：

1. 在「设置 → 存储与格式」把**下载并发**调大（如 8），或用环境变量 `Q2T_DL_CONCURRENCY=8` 覆盖；
2. 上传并行度在任务里调「上传线程」（最大 8）；
3. 服务器本身带宽/线路是硬上限，可通过概览页显示的速度确认瓶颈在哪一侧（下载慢=夸克侧，上传慢=天翼侧）。

**临时目录还需要吗？**
流式模式下不再使用临时目录（v0.1.11 起），设置里的「临时目录」项保留兼容但可忽略。

**间隔 0 的「全天监控」会一直占资源吗？**
不会。监控循环只做目录扫描（一次 API 调用级），无新文件时不产生流量；发现新视频才下载。两次扫描间歇 10 秒，运行中的任务不会重复触发。

**是否支持天翼家庭云？**
不支持，本项目只操作个人云。

---

## 安全说明

- 管理密码使用 bcrypt 存储，会话 Cookie 使用 HMAC 签名，7 天有效；
- 服务默认监听 `0.0.0.0`，请勿直接暴露到公网；需要外网访问时建议放在反向代理 + HTTPS 后面；
- 天翼密码以明文保存在本地 SQLite 中（与多数同类工具一致），请保护好 `data` 目录。

---

## 致谢与许可

- [OpenList-CAS](https://github.com/GitYuA/OpenList-CAS)：`.cas` 工作流、189 秒传与分片上传协议参考；
- [taosync-cas](https://github.com/JzeroM/taosync-cas)：任务化同步、增量与删除源文件的产品思路；
- [OpenList](https://github.com/OpenListTeam/OpenList)：夸克/天翼驱动实现参考。

本项目以 **AGPL-3.0** 发布，仅供学习研究，请遵守相关服务条款与法律法规。
