# 189pic · 传输模块、工作台与 emby 模块

[![CI](https://github.com/JzeroM/189pic/actions/workflows/ci.yml/badge.svg)](https://github.com/JzeroM/189pic/actions/workflows/ci.yml)
[![Release](https://github.com/JzeroM/189pic/actions/workflows/release.yml/badge.svg)](https://github.com/JzeroM/189pic/actions/workflows/release.yml)
[![Docker Pulls Transfer](https://img.shields.io/docker/pulls/miuior/189pic_transfer)](https://hub.docker.com/r/miuior/189pic_transfer)
[![Docker Pulls Bench](https://img.shields.io/docker/pulls/miuior/189pic_bench)](https://hub.docker.com/r/miuior/189pic_bench)
[![Docker Pulls Emby](https://img.shields.io/docker/pulls/miuior/189pic_emby)](https://hub.docker.com/r/miuior/189pic_emby)
[![License: AGPL-3.0](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)

189pic 包含三个可独立部署的 Go 服务，均有内置 Web 控制台和 Docker 双架构镜像（`linux/amd64` / `linux/arm64`）：

| 模块 | Docker 镜像 | 默认端口 | 数据目录 | 作用 |
| --- | --- | --- | --- | --- |
| 传输模块 | `miuior/189pic_transfer` | `9696` | `/data`（挂载 `./data:/data`） | 把夸克网盘视频同步到天翼云盘，生成 `.cas` 元数据并安全清理源文件 |
| 工作台 | `miuior/189pic_bench` | `9697` | `/data-bench`（挂载 `./data-bench:/data-bench`） | 管理多个传输节点、传输任务、转存追更、TMDB 追更、模板社区、账号与重复优先级 |
| emby 模块 | `miuior/189pic_emby` | 管理/STRM `9999`，Emby 客户端 `6666` | `/data-emby`、`/emby-strm`、`/emby-organized`（挂载 `./data-emby:/data-emby`、`./emby-strm:/emby-strm`、`./emby-organized:/emby-organized`） | 监控天翼 `.cas` 生成 STRM，提供 Emby 客户端反代、播放 302 与和谐资源留档 |

三个镜像完全独立：可以只部署其中一个，或分别部署在不同设备/VPS 上组合使用。工作台通过传输模块的集成接口连接节点，不共享数据库；emby 模块同样使用独立数据库和独立天翼账号。

> 原镜像 `miuior/189pic` 已更名为 `miuior/189pic_transfer`，旧镜像不再更新。

---

## 功能概览

### 传输模块 `189pic_transfer`

- **夸克 → 天翼 CAS 流水线**：分块并发下载、严格按序计算 MD5 / 分片 MD5、分片就绪即上传；全部完成后生成 `文件名.cas`，删除天翼实体文件，只保留 `.cas`。
- **多账号管理**：夸克 Cookie 账号与天翼账号独立管理，支持多账号、默认账号、Cookie 自动回写、天翼扫码登录与定时保活。
- **传输任务**：源目录、目标目录、扩展名过滤、文件名包含规则、上传线程、并行文件数、间隔监控/cron、完成后删除源、逐层清理空目录、目标已有同名 `.cas` 跳过（忽略视频扩展名，`a.mp4.cas` 与 `a.mkv.cas` 视为同名 CAS）、洗码开关；支持外部追更门控清理；门控追更任务额外按「同目录同剧集同季同集」匹配已有 CAS，不同清晰度变体不再重复生成，普通任务仍只按同名 CAS 跳过以允许同集多版本共存，电影始终只按同名 CAS；仅在运行有文件成功传输后自动保存传输快照（删除任务后仍保留，详见工作台「传输快照」）。
- **停止与续传**：停止任务会取消运行并暂停自动触发；有断点时显示「续传」「从头开始」。失败文件进入失败页签，可带确认弹窗「重试」或「放弃」；不提供单文件停止/续传按钮。
- **传输洗码**：可选在文件末尾追加确定性时间尾巴，改变指纹避免秒传；尾巴长度由工作台统一同步到各节点。
- **节点集成接口**：供工作台代理管理任务、账号、目录、性能设置、追更门控进度与按季源清理。
- **备份还原**：导出/导入完整数据库备份，支持 WebDAV 定时同步到所选目录。

### 工作台 `189pic_bench`

- **多传输节点**：添加、测试、编辑多个 VPS 传输节点（地址 + 集成 Token），按节点路由任务并独立配置传输与性能参数；单节点离线不影响其他节点。
- **传输任务管理**：在工作台创建/编辑/删除/运行/停止/重置记录远端传输任务，浏览节点目录；任务卡片实时显示总下载/总上传速度、阶段与 ETA，顶部汇总所有运行中任务速度；任务停止且可续传时显示「续传」「从头开始」。
- **完整运行记录**：工作台可按任务查看运行历史、选中运行详情（状态/耗时/流量/平均上下行速度/秒传/文件明细）和实时日志（运行中每 2 秒增量刷新）；传输模块界面不再展示运行记录和概览中的正在运行/最近运行。
- **可续传队列**：工作台文件队列包含进行中/等待中/可续传/成功/失败/其他；任务停止时进行中的文件进入「可续传队列」并保留进度，点击任务「续传」后重新回到「进行中」继续传输。
- **传输快照**：每次运行至少有文件成功传输时自动在传输节点保存快照（任务配置、运行汇总、文件明细），无成功传输文件的失败/取消/仅跳过/空运行不生成快照；删除传输任务后已有快照仍保留；工作台「传输快照」页签可按节点/全部节点筛选查看、导出 JSON、单条删除，或勾选/全选后批量删除（带确认弹窗）。
- **聚合资源搜索**：工作台「资源搜索」页签借鉴 PanSou 思路，按资源名称并发搜索多个 Telegram 公开频道（直接请求 `t.me/s/{channel}?q=关键词`，无需同步/本地索引）；严格按关键词相关性过滤无关结果，支持可选包含词/排除词、标题/标签/图片提取、夸克链接与提取码解析、来源/时间排序与分享 ID 去重合并；结果可复制链接（含提取码）或一键带入新建追更任务；搜索支持短时缓存与「刷新搜索」强制刷新。来源管理仅支持批量添加 Telegram 频道；工作台设置独立「网络代理」，仅 TMDB 与 Telegram 资源搜索可勾选使用代理。
- **登录稳定性与容错**：夸克 Cookie 模式持续吸收并持久化响应下发的 `__puus`/`__pus` 会话 Cookie；天翼 189 会话支持 `InvalidSessionKey`/`userSessionBO is null` 自动刷新、`UserInvalidOpenToken` 自动用 RefreshToken 换新 AccessToken 并持久化，keepAlive 失败自动恢复；夸克与天翼只读请求均支持最多 3 次短暂退避重试，临时网络/接口异常不再误报 Cookie 失效或登录失效；网盘/分享目录选择器参考 OpenList 思路：独立上下文缓存与并发合并、过期失败返回上次目录、stoken 失败刷新重试、子目录按目录 ID 导航、前端自动重试/行内重试/请求序号防竞态、大目录并发分页。
- **转存追更**：定时检查夸克分享链接，复选框选择目录/文件，按扩展名过滤，镜像子目录，选择/新建/重命名目标目录，自动重命名并去重；支持 TMDB 图文搜索、季/集进度、链接失效检测、重新追更与自动重建目标目录。
- **自动门控清理**：按保存目录自动匹配各节点开启外部追更门控的传输任务；门控 CAS 进度达到 100% 即自动按季/电影/文件模式创建清理任务，节点只删除已有 CAS/完成记录的夸克源视频并清理空目录，清理成功后追更任务自动归档到「已完成归档」并从追更列表隐藏，保留归档快照与清理日志；清理失败/阻塞继续重试并保留卡片；异常中断的「清理中」任务启动或超时自动恢复重试。
- **模板社区**：内置电影/剧集/动漫/综艺标准与规格模板（均只重命名文件、不创建目录，字段分隔符统一使用 `.`），支持自定义模板 CRUD、JSON 导入导出、分类标签、语法说明、实时预览；每张模板（含内置）带「在新建追更任务中可选」复选框，默认不勾选，只有勾选的模板才在新建追更任务下拉中显示；完整语法见 [docs/rename-template-syntax.md](docs/rename-template-syntax.md)。
- **重复优先级**：全局配置质量（分辨率、HDR、位深、片源、视频编码、帧率、音频编码、音频声道、版本、修正标记、发布组）→ 字节 → 扩展名，小类与标签可拖拽排序；旧配置自动迁移。
- **账号管理**：工作台本地夸克账号仅用于转存追更；节点夸克/天翼账号在对应传输模块维护。
- **追更快照与归档**：完成时生成不可变快照，可查看并导出 JSON；删除任务保留已转存记录、快照与清理日志。
- **备份还原**：导出/导入完整工作台数据库备份，支持 WebDAV 定时同步到所选目录。
- **界面体验**：明暗主题、移动端适配、统一弹窗层级（Esc/遮罩只关最上层）、目录选择器新建文件夹置顶。

### emby 模块 `189pic_emby`

- **CAS 扫描与懒解析 STRM**：独立天翼账号扫码登录；监控目录和天翼临时还原目录均可在页面直接浏览天翼云盘目录选择（支持新建文件夹）；扫描阶段只做目录增量对比与 `.cas` 文件名识别并生成 STRM，不读取 `.cas`、不还原视频；首次播放时才读取小 `.cas` 元数据解析并缓存到 SQLite，兼容新旧 CAS（旧 CAS 回退 `cas.SliceSize(size)`，新 CAS 严格使用载荷 `slice_size`）；扫描只新增/更新/标记缺失，绝不自动删除天翼文件、目录或本地 STRM。
- **播放 302 与临时还原**：`9999` 提供管理页面与 STRM 内容地址 `/play/{token}`；播放时在可配置固定天翼临时目录中以唯一临时名秒传还原视频，取最终天翼直链后仅按临时 fileId 删除还原实体，保留 `.cas`；同一 CAS 并发播放单飞合并、直链短缓存时间可配置（默认 60 秒，0 可关闭），并带并发上限和背压保护。
- **Emby 客户端反代**：`6666` 作为 Emby 客户端入口，普通请求反代至 Emby 服务器 `8096`（不占用 8096）并保留 HTTPS 内穿传入的 `X-Forwarded-Proto/Host`；拦截 `/Videos/{id}/stream` 等播放请求，经客户端 Token 或 API Key 查询 Emby Item Path（同时尝试 Item.Path 与 MediaSources.Path，并支持直接解析 `/play/{token}` URL）。Emby 4.9+ 移除了 `GET /Items/{id}` 单条路由，模块会自动改用 `/Users/{UserId}/Items/{id}`（从 `/Users`/`/Users/Public` 解析用户 Id），并在详情接口不可用时读取 `/Items/{id}/File` 的 STRM 原文直接解析 `/play/{token}`；同时匹配原始 STRM 目录与整理目录路径后直接 302 到天翼 CDN。默认开启「禁止播放流回退 Emby（只允许 302）」：未匹配资源直接返回 502 错误，不再回退 Emby 流式代理；转码/HLS 请求（`.m3u8`、`hls1` 等）也会被拦截报错以停止占用上传带宽；可在设置中关闭恢复回退行为。管理页「播放日志」实时显示最近 6666 播放拦截结果、Emby 路径、Token 来源和失败原因。
- **内置分类整理**：支持 TMDB 识别与默认分类（华语/欧美/日韩/动画电影、国产剧/港台剧/欧美剧/日韩剧/动漫/儿童/综艺/纪录片/其他剧集/其他电影）、文件夹 + 文件名 + 有意义的监控根目录识别、原路径 TMDB ID 提取；TMDB 搜索按标题与媒体类型取完整候选后，在本地优先用文件名/文件夹/根目录解析出的年份唯一匹配，同一年仍有多个候选才进入人工确认；按识别规范重命名目录和 `.strm` 文件（带年份与 `{tmdb=ID}` 大括号 TMDB 标记，如 `功夫 (2026) {tmdb=1272405}`，便于 Emby 识别），硬链接到独立整理目录，增量同步、校验修复、规则/模板变更分批重建；开启自动刷新时整理路径变化后自动刷新 Emby 媒体库；整理记录支持分页、关键词模糊搜索、路径搜索、排序、全选/多选批量重新整理及手动搜索 TMDB 选择电影/剧集/季/集匹配。整理记录页仅提供重新整理与手动匹配，不提供删除 CAS 或删除 STRM。
- **资源 / STRM 管理**：资源页与整理记录同样支持服务端分页、关键词模糊搜索、路径搜索（支持反斜杠）、状态/分类筛选、排序与每页条数切换；仅提供「删除 STRM」：同步删除原始 STRM、该 STRM 对应的空文件夹、对应资源记录、整理记录、整理硬链接与空整理目录，保留天翼 CAS 与 CAS 维度手动 TMDB 匹配；下次扫描发现 CAS 仍在时自动重建资源记录、STRM 与目录并重新整理。整理记录页仅提供重新整理与手动匹配，不提供删除 CAS 或删除 STRM。
- **和谐资源完整删除**：仅确定性原因（如 `fileDataExists != 1`）自动进入「和谐资源」，临时错误不归档；支持手动重新检测与「删除 CAS」完整级联删除（天翼 CAS、本地原始 STRM、整理目录硬链接及空目录，以及 SQLite 留档、资源、整理记录、整理队列、资源级手动匹配覆盖和直链缓存）。
- **稳定与风控规避**：目录/文件快照持久化、目录级 diff、失败不更新、缺失只标记、目录/请求/耗时预算断点续扫、串行限流、429 退避、冷热优先级；后台整理/TMDB 任务与播放隔离，SQLite WAL 多读连接、短事务、分页查询、TMDB 缓存/退避/熔断、优雅关闭；支持扫描变化后自动刷新 Emby 媒体库。

---

## 部署：Docker 镜像独立部署

### 1. 单独部署传输模块 `miuior/189pic_transfer`

```bash
docker run -d --restart unless-stopped \
  --name 189pic-transfer \
  -p 9696:9696 \
  -v "$PWD/data:/data" \
  -e TZ=Asia/Shanghai \
  -e PORT=9696 \
  -e ADMIN_PASSWORD=admin \
  miuior/189pic_transfer:latest
```

也可以使用只包含传输模块的 Compose 文件：

```yaml
# docker-compose.transfer.yml
services:
  189pic-transfer:
    image: miuior/189pic_transfer:latest
    container_name: 189pic-transfer
    restart: unless-stopped
    ports:
      - "9696:9696"
    volumes:
      - ./data:/data
    environment:
      - TZ=Asia/Shanghai
      - PORT=9696
      - ADMIN_PASSWORD=admin
```

```bash
docker compose -f docker-compose.transfer.yml up -d
```

- 访问 `http://服务器IP:9696`，无用户名，密码为 `ADMIN_PASSWORD`（默认 `admin`，首次登录后请立即修改）。
- 配置、账号、任务、运行记录、备份均在 `./data`（容器内 `/data`）。
- 在传输模块「设置」中生成集成 Token，供工作台连接使用。

> **RAM ≤ 1G 的主机请先加 swap 再启动**：传输高峰匿名内存可达 ~400 MB，无 swap 可能触发 OOM Kill。可执行 `fallocate -l 1G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile` 并写入 `/etc/fstab`；也可在工作台节点「传输与性能」调低内存预算。

### 2. 单独部署工作台 `miuior/189pic_bench`

```bash
docker run -d --restart unless-stopped \
  --name 189pic-bench \
  -p 9697:9697 \
  -v "$PWD/data-bench:/data-bench" \
  -e TZ=Asia/Shanghai \
  -e PORT=9697 \
  -e DATA_DIR=/data-bench \
  -e ADMIN_PASSWORD=admin \
  miuior/189pic_bench:latest
```

只包含工作台的 Compose 文件：

```yaml
# docker-compose.bench.yml
services:
  189pic-bench:
    image: miuior/189pic_bench:latest
    container_name: 189pic-bench
    restart: unless-stopped
    ports:
      - "9697:9697"
    volumes:
      - ./data-bench:/data-bench
    environment:
      - TZ=Asia/Shanghai
      - PORT=9697
      - DATA_DIR=/data-bench
      - ADMIN_PASSWORD=admin
      # 可选：首次启动写入 TMDB 配置
      # - TMDB_API_KEY=你的Key
      # - TMDB_PROXY=代理地址
```

```bash
docker compose -f docker-compose.bench.yml up -d
```

- 访问 `http://设备IP:9697`，默认密码 `admin`。
- 配置、追更任务、模板、本地夸克账号、传输节点、备份均在 `./data-bench`（容器内 `/data-bench`）。
- 部署后进入「传输节点」添加各 VPS 传输模块地址和集成 Token；转存追更不依赖节点在线。

### 3. 单独部署 emby 模块 `miuior/189pic_emby`

```bash
docker run -d --restart unless-stopped \
  --name 189pic-emby \
  --add-host=host.docker.internal:host-gateway \
  -p 9999:9999 \
  -p 6666:6666 \
  -v "$PWD/data-emby:/data-emby" \
  -v "$PWD/emby-strm:/emby-strm" \
  -v "$PWD/emby-organized:/emby-organized" \
  -e TZ=Asia/Shanghai \
  -e DATA_DIR=/data-emby \
  -e STRM_DIR=/emby-strm \
  -e ORGANIZED_DIR=/emby-organized \
  -e PORT=9999 \
  -e EMBY_CLIENT_PORT=6666 \
  -e ADMIN_PASSWORD=admin \
  -e EMBY_PLAY_BASE_URL=http://192.168.1.10:9999 \
  -e EMBY_BACKEND_URL=http://host.docker.internal:8096 \
  -e TMDB_API_KEY=你的TMDBKey \
  miuior/189pic_emby:latest
```

只包含 emby 模块的 Compose 文件：

```yaml
# docker-compose.emby.yml
services:
  189pic-emby:
    image: miuior/189pic_emby:latest
    container_name: 189pic-emby
    restart: unless-stopped
    ports:
      - "9999:9999"
      - "6666:6666"
    volumes:
      - ./data-emby:/data-emby
      - ./emby-strm:/emby-strm
      - ./emby-organized:/emby-organized
    extra_hosts:
      - "host.docker.internal:host-gateway"
    environment:
      - TZ=Asia/Shanghai
      - DATA_DIR=/data-emby
      - STRM_DIR=/emby-strm
      - ORGANIZED_DIR=/emby-organized
      - PORT=9999
      - EMBY_CLIENT_PORT=6666
      - ADMIN_PASSWORD=admin
      # 可选：TMDB API Key / 代理，用于内置分类整理
      # - TMDB_API_KEY=你的TMDBKey
      # - TMDB_PROXY=http://代理地址:7890
      # 请改成 Emby 可访问的模块地址，例如 http://192.168.1.10:9999
      - EMBY_PLAY_BASE_URL=http://192.168.1.10:9999
      # Emby 在宿主机时用 host.docker.internal；如在同一 Compose 网络改为 http://<emby服务名>:8096
      - EMBY_BACKEND_URL=http://host.docker.internal:8096
```

```bash
docker compose -f docker-compose.emby.yml up -d
```

- 管理页面：`http://设备IP:9999`，默认密码 `admin`。
- Emby 客户端入口：`http://设备IP:6666`；Emby 服务器仍监听自己的 `8096` 端口，emby 模块不占用 `8096`。
- 配置、账号、扫描快照与留档在 `./data-emby`（容器内 `/data-emby`）；生成的 STRM 在 `./emby-strm`（容器内 `/emby-strm`）。
- **Emby 服务器需要能读取同一份 STRM 目录**：把宿主机 `./emby-strm` 也挂载给 Emby；Emby 媒体库根目录请指向整个 STRM 目录对应位置（例如 Emby 容器内 `/media`）。只要媒体库指向整个 STRM 根目录，即使模块内是 `/emby-strm`、Emby 内是 `/media`，模块也会按相对路径自动匹配，路径映射留空即可；仅当特殊挂载无法自动匹配时才填写「设置 → Emby 媒体库路径映射」，格式为 `Emby看到的目录=本模块STRM目录`，例如 `/media=/emby-strm`。
- **内置整理目录**：宿主机 `./emby-organized` 挂载给 emby 模块为 `/emby-organized`，并建议只读挂载给 Emby 作为媒体库目录；`STRM_DIR` 与 `ORGANIZED_DIR` 必须在同一个宿主机文件系统上，否则无法创建硬链接。Emby 媒体库可以指向原始 STRM 目录或整理目录，6666 会同时识别两处路径并直接 302；整理目录路径发生变化且开启「Emby 自动刷新」时会通知 Emby 刷新媒体库。
- **`EMBY_PLAY_BASE_URL` 必须是 Emby/客户端可访问的完整模块地址**（`http://` 或 `https://` 开头），不能写容器内 `127.0.0.1:9999`；也可以在启动后到页面「设置」修改，保存后会自动重建已有 STRM。
- **`EMBY_BACKEND_URL` 是 Emby 后端反代目标**：Emby 在宿主机时用 `http://host.docker.internal:8096`（需 `--add-host=host.docker.internal:host-gateway`）；Emby 与 emby 模块在同一 Docker 网络时用 `http://<emby服务名>:8096`；容器内不能用 `127.0.0.1:8096` 访问另一个容器或宿主机 Emby。
- 天翼账号扫码、监控目录、天翼临时目录（页面可直接选目录或新建文件夹）、扫描预算/限流与 Emby API Key 均在 emby 模块管理页面配置；状态页以易读列表展示运行诊断和当前配置摘要。

### 4. 同一台设备同时部署三个模块（可选）

仓库根目录的 `docker-compose.yml` 提供三个独立服务，可整体启动或只启动其中一个：

```bash
docker compose up -d                      # 三个都启动
docker compose up -d 189pic-transfer      # 只启动传输模块
docker compose up -d 189pic-bench         # 只启动工作台
docker compose up -d 189pic-emby          # 只启动 emby 模块
```

三个服务仍使用各自镜像、端口与数据卷：

- `189pic-transfer`：`miuior/189pic_transfer:latest`，`9696:9696`，`./data:/data`
- `189pic-bench`：`miuior/189pic_bench:latest`，`9697:9697`，`./data-bench:/data-bench`
- `189pic-emby`：`miuior/189pic_emby:latest`，`9999:9999` 与 `6666:6666`，`./data-emby:/data-emby`、`./emby-strm:/emby-strm`、`./emby-organized:/emby-organized`

启动前可通过 `.env` 或环境变量设置 `EMBY_PLAY_BASE_URL`、`EMBY_BACKEND_URL`；未设置时 Compose 默认分别为 `http://127.0.0.1:9999` 与 `http://host.docker.internal:8096`，请按上面说明改成实际可达地址，或在页面「设置」中修改。

### 5. 本地构建运行

需要 Go 1.26+：

```bash
git clone https://github.com/JzeroM/189pic.git && cd 189pic

# 传输模块
CGO_ENABLED=0 go build -o 189pic-transfer .
DATA_DIR=./data PORT=9696 ADMIN_PASSWORD=admin ./189pic-transfer

# 工作台
CGO_ENABLED=0 go build -o 189pic-bench ./cmd/189pic-workbench
DATA_DIR=./data-bench PORT=9697 ADMIN_PASSWORD=admin ./189pic-bench

# emby 模块
CGO_ENABLED=0 go build -o 189pic-emby ./cmd/189pic-emby
DATA_DIR=./data-emby STRM_DIR=./emby-strm ADMIN_PASSWORD=admin \
EMBY_PLAY_BASE_URL=http://192.168.1.10:9999 EMBY_BACKEND_URL=http://127.0.0.1:8096 \
./189pic-emby
```

### 环境变量

**传输模块**

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DATA_DIR` | `./data`（容器 `/data`） | 数据库、日志、检查点、溢出缓冲与备份目录 |
| `PORT` | `9696` | Web 端口 |
| `ADMIN_PASSWORD` | `admin` | 仅首次初始化时写入数据库 |
| `TZ` | 容器 `Asia/Shanghai` | 调度使用时区 |
| `Q2T_SLICE_SIZE` / `Q2T_SLICE_SIZE_MB` | 空 | 覆盖/固定上传分片大小（排障用） |
| `Q2T_STREAM_WINDOW` / `Q2T_MEM_BUDGET_MB` | 节点配置 | 预取深度与分片内存预算 |
| `Q2T_MAX_CONN` / `Q2T_READ_CONCURRENCY` | 节点配置 | 全局并发连接与每片下载并发 |
| `Q2T_FILE_PARALLEL` | 任务设置 | 并行文件数全局回退默认 |
| `Q2T_DOWN_LIMIT_KBPS` / `Q2T_UP_LIMIT_KBPS` | 节点配置 | 上下行限速（KiB/s） |
| `Q2T_TEMP_DIR` | `DATA_DIR/spill` | 超预算溢出缓冲目录 |
| `Q2T_STALL_TIMEOUT` | `60` | 传输停滞超时（秒） |
| `Q2T_MEM_LOG` | 空 | 设为 `1` 每 30 秒打印堆内存 |

**工作台**

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DATA_DIR` | `./data-bench`（容器 `/data-bench`） | 数据库、日志、备份目录 |
| `PORT` | `9697` | Web 端口 |
| `ADMIN_PASSWORD` | `admin` | 仅首次初始化时写入数据库 |
| `TZ` | 容器 `Asia/Shanghai` | 调度与显示时区 |
| `TMDB_API_KEY` | 空 | 仅在尚未配置时写入初始 TMDB Key |
| `TMDB_PROXY` | 空 | 仅在尚未配置时写入初始 TMDB 代理 |

> 传输性能参数推荐在工作台「传输节点 → 传输与性能」按节点配置，修改后立即同步节点。

**emby 模块**

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DATA_DIR` | `./data-emby`（容器 `/data-emby`） | 独立 SQLite 数据库目录 |
| `STRM_DIR` | `./emby-strm`（容器 `/emby-strm`） | 生成 STRM 的本地根目录，需让 Emby 服务器可读取 |
| `ORGANIZED_DIR` | `./emby-organized`（容器 `/emby-organized`） | 内置整理硬链接输出目录，需与 `STRM_DIR` 同文件系统，挂载给 Emby 作为媒体库 |
| `TMDB_API_KEY` | 空 | 可选 TMDB API Key，可在页面设置中配置 |
| `TMDB_PROXY` | 空 | 可选 TMDB 代理地址（兼容旧配置，启动时自动迁移到设置页「TMDB 网络代理」） |
| `TMDB_LANGUAGE` | `zh-CN` | TMDB 语言 |
| `EMBY_ADMIN_PORT` / `PORT` | `9999` | 管理页面、STRM 内容与播放 302 端口 |
| `EMBY_CLIENT_PORT` | `6666` | Emby 客户端入口与播放反代端口 |
| `ADMIN_PASSWORD` | `admin` | 仅首次初始化时写入数据库 |
| `EMBY_PLAY_BASE_URL` | 空（默认 `http://127.0.0.1:9999`） | 写入 STRM 的模块访问基址，必须是完整 `http://` 或 `https://` 地址（支持域名、公网/内网 IP、显式/默认端口与路径前缀），修改后自动重建已有 STRM；Docker 中需填写 Emby/客户端可访问的宿主机地址或域名 |
| `EMBY_BACKEND_URL` | `http://127.0.0.1:8096` | 6666 反代目标 Emby 服务器地址，不占用 8096 端口；Docker 中按上述网络说明填写宿主机或同一网络内的 Emby 地址 |
| `TZ` | 容器 `Asia/Shanghai` | 调度与显示时区 |

- Emby 客户端填写 `http://<Emby地址>:6666`；STRM 内播放地址使用「模块访问地址 + `/play/<token>`」。6666 默认禁止播放流回退 Emby（只允许 302），可在模块「设置」关闭；页面「播放日志」可实时查看最近 500 条 6666 播放拦截与失败原因。
- 天翼账号、监控目录、临时还原目录（页面可直接选目录或新建文件夹）、扫描预算/限流与 Emby API Key 均在 emby 模块管理页面配置。
- Emby 媒体库根目录指向整个 STRM 目录时通常无需配置路径映射；路径挂载前缀不同（如 Emby 内 `/media`、模块内 `/emby-strm`）也会按相对路径自动匹配。仅特殊挂载无法匹配时才在「设置 → Emby 媒体库路径映射」填写，例如 `/media=/emby-strm`。
- 内置整理默认模板示例：`国产剧/剧名 (年份) {tmdb=ID}/Season 01/剧名 (年份) - S01E01 {tmdb=ID}.strm`；可在「设置」修改模板/分类规则并恢复默认，在「整理记录」页预览、搜索、排序、手动匹配 TMDB 或批量重新整理；在「资源 / STRM」页分页搜索/筛选资源并仅执行「删除 STRM」，在「和谐资源」页可重新检测或「删除 CAS」执行完整级联删除。
- 直链缓存秒数在页面「设置」中配置（默认 1800 秒，0 表示每次播放重新获取直链，最大 43200 秒）；起播优先读取 STRM 原文快速解析播放地址，Emby Item 查询并发执行并使用 2 秒短超时，显著缩短起播等待。TMDB 支持「API 替代地址」「图片替代地址」，网络代理按协议/地址/端口/用户名/密码分字段配置并可单独勾选「TMDB 请求使用代理」；管理界面支持明暗双主题（首次访问跟随系统）。数据目录与整理目录请使用本地持久卷，避免网络文件系统锁和跨文件系统硬链接。

---

## 使用指南

### 账号分离

- **工作台本地夸克账号**：工作台「账号管理」→「+ 添加本地夸克账号」，仅用于转存追更读取分享和保存文件。
- **节点夸克/天翼账号**：在对应传输模块「账号管理」维护，用于传输节点浏览目录、下载、上传和清理。
- 浏览器登录 <https://pan.quark.cn> → F12 → Network 复制完整 Cookie（需含 `__puus`）→ 粘贴保存并测试；Cookie 不回显，失效后重新粘贴。
- 天翼账号只需填写名称和备注，保存后扫码登录；登录态保存在传输节点本地并自动保活。

### 传输任务与续传

- 传输任务字段：源目录、目标目录、视频扩展名（`*` 全部）、文件名包含规则（`;` 分隔、满足任一）、上传线程（1~32）、并行文件数（默认 4，无上限）、运行方式（间隔；`0` = 持续监控，仅在发现新资源时启动运行 / cron）、已完成清理选项、洗码等。
- 停止任务后主按钮变为「续传」，旁边「从头开始」带确认弹窗并清除该任务检查点；均按源目录作用域，不影响其他任务。
- 检查点每分片原子更新，传输成功即删除，7 天过期；源文件大小/修改时间变化或 189 会话失效时自动回退全量重传。
- 失败文件最多 5 次重试（2s → 6s → 15s → 60s），最终失败进入「失败」页签；「重试」移到队首并清冷却，「放弃」进入其他页签并持久化忽略，源文件变化后重新允许处理。

### 工作台：转存追更

- 新建追更任务：填写分享链接（支持带 `#/list/share/<目录ID>` 的网页分享链接，等价按分享根目录处理）→「读取分享」→ 勾选目录/文件（父目录和子目录独立勾选，未勾选的子目录及文件不保存；所选目录本身与父路径不保存）→ 选择目标夸克目录（支持新建/重命名）→ 扩展名、最大更新天数（默认 10）、间隔/cron、重命名模板 → 可搜索 TMDB 选择条目/季。重命名时 TMDB 选中条目的年份优先于文件名/目录解析年份；支持勾选「忽略年份」：统一屏蔽文件名/目录/TMDB 年份，任务名本身包含年份时仍保留在 `{title}` 中。
- 保存后立即首次检查；链接失效、所选目录为空或超过最大更新天数无更新时卡片醒目标示，可编辑更换链接、重新选目录后补缺续用。
- 追更进度按追踪季总集数与已转存去重集数汇总，检查时对账目标保存目录并补计此前已存在的转存文件；重置转存记录会先清空记录，下次检查重新扫描目标目录恢复统计（无已转存记录时 CAS 进度回退按保存目录查询）；匹配门控任务时额外显示 CAS 生成进度，节点同时统计天翼目标目录已有 `.cas` 与 `done` 记录并按同目录同剧集去重（电影按同名主干），历史已生成 CAS 也能正确显示；仅对应门控任务「进行中」队列文件路径属于该追更保存目录时卡片显示橙色「正在传输」；追更卡片 TMDB 海报固定左上角完整显示，操作按钮保持单行；列表与门控远程状态拆分加载并带合理超时/缓存与上次成功值回退，慢节点不阻塞页面且不会把已有 CAS 进度误清零。
- 目录勾选后可填全局唯一编号 N：编号目录内容平铺到 `保存目录/Season N`，嵌套编号按最近编号祖先归属；多季总集数叠加为单个进度条。
- 「重新追更」保留记录与快照、清除完成态；「重置转存记录」清空已转存记录与进度；完成时生成不可变快照可导出 JSON。
- 外部门控：工作台按保存目录自动匹配所有节点的门控任务；门控 CAS 进度达到 100% 即自动创建清理任务（不再要求追更已转存进度先完成），TV 按季、电影与文件模式均支持；节点清理只删除已有 CAS/完成记录的源文件并逐层清理空目录（源根目录永不删除）；清理成功后门控追更任务自动归档到「已完成归档」并从追更列表隐藏，归档快照记录清理结果与删除数量，清理日志、已转存记录和任务配置保留；普通任务与未匹配门控的追更任务保持现状；手动标记完成需风险确认并跳过集数校验，仍只删已有 CAS 完成记录的文件；异常退出/超时遗留的「清理中」任务会自动恢复重试。

### 模板社区与语法

- 内置标准模板及电影/剧集/动漫/综艺规格模板（均只修改文件名，不自动创建目录）；支持自定义模板、导入导出与按名称幂等补齐。
- 模板优先级：`临时模板 > 模板社区模板 > 不重命名`。
- 支持 `{title}`、`{tmdbid}`、`{original_name}`、`{file_ext}`、`{season_episode}`、`{resolution}`/`{video_format}`、`{source}`、`{platform}`、`{video_codec}`、`{bit_depth}`、`{hdr}`、`{audio_codec}`、`{audio_channels}`、`{audio_tag}`、`{edition}`、`{customization}`、`{release_group}` 等标签。
- 格式修饰：`{season:02}`、`{season:02|01}`、`{video_codec:upper}`、`{title:lower}`、`{date:yyyyMMdd}`、`{media_type:zh}`。
- 条件：`{if:year}`、`{if:original_name~[CAS]}`、`{if:original_name!~[CAS]}`，支持嵌套；集数范围 `{episode_end}` / `{season_episode}` 与包含条件语法保留给自定义模板使用，内置模板只输出首集且不含 CAS 条件；模板含 `/` 时仍支持手动创建多级目录（内置模板均不含路径）。
- 完整说明与示例见 [docs/rename-template-syntax.md](docs/rename-template-syntax.md)。

### 重复优先级

- 大类固定：质量 → 字节 → 扩展名；任务勾选「忽略扩展名」时跳过扩展名步骤，未勾选时参与比较；全部相同随机保留一个。
- 质量小类默认：分辨率 → HDR → 位深 → 片源 → 视频编码 → 帧率 → 音频编码 → 音频声道 → 版本 → 修正标记 → 发布组。
- 小类与标签均可拖拽排序；`/` 分隔同义别名共享优先级；旧 6 类配置自动保留原顺序并追加新小类。
- 已转存记录按完整目标相对路径与文件名主干生成去重键，跨检查跳过同前缀变体。

---

## 备份还原与 WebDAV 定时同步

传输模块和工作台各自提供「备份还原」页签，备份格式独立、互不混用，支持手动导出/导入和定时同步到 WebDAV 所选目录。

### 手动备份与还原

- **导出**：下载 zip 备份包（`manifest.json` + 完整 SQLite 数据库快照），文件名如：
  - `189pic-transfer-backup-v0.6.6-20261225-180000.zip`
  - `189pic-bench-backup-v0.6.6-20261225-180000.zip`
- **导入**：选择 zip 上传，校验模块类型、格式版本、SHA-256 校验和、SQLite 完整性、必要表结构与配置 JSON；跨模块、损坏或不兼容备份会被拒绝。
- 还原前自动生成当前数据库安全备份到数据目录 `backups/pre-restore-*.zip`。
- 校验通过后原子替换数据库并自动重启进程（Docker 由 `restart` 策略拉起；本地 Linux 二进制自动重新执行），使调度器、账号客户端和配置缓存全部重新加载。
- 导入会覆盖当前全部配置、账号、任务和记录并中断正在运行的任务；重启后使用**备份中的管理密码**重新登录。

**包含范围**

- 传输模块：管理密码、集成 Token、传输/洗码/网络调优配置、夸克/天翼账号及登录态、传输任务、运行记录、完成/忽略记录、传输快照、元数据缓存、外部进度、WebDAV 同步配置。
- 工作台：管理密码、TMDB 配置、全局 cron、洗码设置、重复优先级、本地夸克账号、传输节点、追更任务、已转存记录、模板社区、追更快照、门控清理队列、WebDAV 同步配置。
- **不包含**：日志文件、上传断点检查点、临时溢出缓冲。账号 Cookie、Token、密码哈希及 WebDAV 密码均在备份中，请妥善保管备份文件。

**迁移提示**

- 新设备部署对应镜像后进入「备份还原」导入备份即可恢复。
- 如果工作台备份中的传输节点地址/Token 与新部署的传输模块不一致，请重新生成传输模块集成 Token 并在工作台节点配置中更新。
- 两端分别迁移时需分别导出/导入各自备份，且不能跨模块导入。

### WebDAV 定时同步

在任一模块的「备份还原」→「WebDAV 定时同步」中配置：

1. 填写 WebDAV 地址（如 `https://dav.example.com/remote.php/dav/files/user`）、用户名、密码。
2. 点击「浏览选择目录」，在远程目录树中选择目标目录（支持新建子目录、选择根目录或手动输入路径）；目录不存在时同步会自动逐级创建。
3. 勾选「启用定时同步」，选择间隔同步（分钟，默认 1440）或 cron（支持 5/6 段与 `@daily` 等描述符）。
4. 设置保留最近份数（默认 10，`0` 表示不清理）；只清理匹配当前模块备份文件名前缀的旧 zip，不会删除目录内其他文件。
5. 可随时「测试连接」或「立即同步」；页面显示最近同步时间、成功/失败状态、文件名、错误与下次计划时间。

同步流程先生成一致快照并上传为临时文件，支持 `MOVE` 时原子改名为最终文件，不支持时回退直接 PUT。同步失败只记录状态与日志，不影响本地数据与传输/追更任务；同一模块同一时间只运行一个同步任务。

---

## 数据目录

**传输模块**（容器 `/data`，宿主 `./data`）：

```
data/
├── data.db          # SQLite：配置、账号、传输任务、运行记录、完成/忽略记录、传输快照等
├── checkpoints/     # 断点续传检查点（成功即删，7 天过期）
├── logs/            # 按天切割的运行日志
├── spill/           # 超预算溢出缓冲
└── backups/         # 还原前安全备份等
```

**工作台**（容器 `/data-bench`，宿主 `./data-bench`）：

```
data-bench/
├── data.db          # SQLite：配置、节点、追更任务、模板、快照、账号、清理队列等
├── logs/            # 运行日志
└── backups/         # 还原前安全备份等
```

---

## 常见问题

**夸克 Cookie 失效？** 重新登录夸克网页复制完整 Cookie 更新并测试连接；程序会自动回写刷新后的 `__puus`。

**天翼登录失败或一直弹验证码？** 优先使用扫码登录；密码登录时按提示完成验证码。仍失败请附页面提示与 `data/logs` 对应日志排查。

**程序反复重启 / 任务报「程序重启，运行中断」？** 多为容器被 OOM Kill 后拉起。用 `docker inspect 189pic-transfer --format 'OOMKilled={{.State.OOMKilled}} Restarts={{.RestartCount}}'` 确认；调低节点内存预算或给宿主加 swap，可设 `Q2T_MEM_LOG=1` 观察堆内存。

**删除夸克源文件还能找回吗？** 不能，删除时会同时清空回收站。请先小范围试运行确认流程。

**能恢复 `.cas` 吗？** 本项目专注「复制 + 生成 CAS + 删除源文件」，不内置恢复入口；恢复可继续使用 OpenList-CAS，超过 9.7559 GiB 的文件需使用支持 `slice_size` 的版本（见 [docs/cas-compat.md](docs/cas-compat.md)）。

**传输很慢？** 夸克单连接常限速 ~100 KiB/s；可在工作台节点「传输与性能」调大下载并发、上传线程和预取深度，先用概览页测速定位瓶颈。预取越深临时磁盘占用越大。

**支持天翼家庭云吗？** 不支持，只操作个人云。

**备份还原后为什么需要重新登录？** 还原后服务自动重启，会话密钥随机重建，且登录密码以备份中的数据库为准；使用备份时的管理密码登录即可。

---

## 开发与发布

```bash
go vet ./...
go test ./... -count=1
go build -o 189pic-transfer .
go build -o 189pic-bench ./cmd/189pic-workbench
go build -o 189pic-emby ./cmd/189pic-emby
```

```
internal/cas        CAS 编解码、分片策略、MD5/分片 MD5
internal/cloud189   天翼个人云：登录、签名、列目录、分片上传、删除、容量
internal/quark      夸克：Cookie 请求、列目录、下载链接、转存追更/删除
internal/wash       传输洗码
internal/store      SQLite：配置、传输/追更任务、账号、模板、快照、清理队列
internal/backup     全量备份/还原、WebDAV 客户端、定时同步与目录浏览
internal/share      转存追更引擎、进度、门控清理调度
internal/shareweb   工作台 HTTP API + 内嵌 Web 控制台
internal/web        传输模块 HTTP API + 内嵌 Web 控制台
internal/emby       emby 模块：天翼 CAS 扫描、STRM 生成、播放 302 与 Emby 反代
internal/syncer     传输引擎：扫描、下载、上传、CAS、删除、调度、断点续传
docs/               实现细节、CAS 兼容与模板语法文档
```

- CI 工作流测试全量 Go 代码并分别构建、烟测三个 Docker 镜像。
- Release 工作流在推送 `v*` 标签时分别构建并推送双架构镜像：
  - `miuior/189pic_transfer`
  - `miuior/189pic_bench`
  - `miuior/189pic_emby`
- 每个镜像标签：`latest`、`vX.Y.Z`、`sha-<短提交>`。
- 使用仓库 Secrets `DOCKERHUB_USERNAME`、`DOCKERHUB_TOKEN`（需对上述三个 Docker Hub 仓库有写权限）。

---

## 安全

- 管理密码使用 bcrypt 存储，会话 Cookie 使用 HMAC 签名，7 天有效；服务重启后需重新登录。
- 备份包含账号 Cookie、天翼登录态、集成 Token、密码哈希与 WebDAV 密码，请仅在可信环境保存和传输，建议使用 HTTPS 与受控 WebDAV 账户。
- 服务默认监听 `0.0.0.0`，请勿直接暴露公网；外网访问请置于反向代理 + HTTPS 后。
- 天翼密码以明文保存在传输模块本地 SQLite 中，请保护好 `data` 目录。

## 许可与致谢

- [OpenList-CAS](https://github.com/GitYuA/OpenList-CAS)：`.cas` 工作流、189 秒传与分片上传协议参考；
- [taosync-cas](https://github.com/JzeroM/taosync-cas)：任务化同步、增量与删除源文件的产品思路；
- [OpenList](https://github.com/OpenListTeam/OpenList)：夸克/天翼驱动实现参考。

本项目以 **AGPL-3.0** 发布，仅供学习研究，请遵守相关服务条款与法律法规。
