# 实现细节

本文记录传输引擎、内存模型与断点续传的内部实现；面向普通用户的操作见 [README](../README.md)。

## 顺序流水线

传输严格照搬上游 OpenList / 189pc `StreamUpload` 的结构，不走旧版的乱序装配 / 单流 / 全并发 / 自动降级通道：

```
net.Downloader（整文件流水线：10 MiB 块、3 连接持续、乱序装配、块复用）
  → ResumableReader（中断续读）
  → StreamSectionReader（严格按序切片，按需取块、用完归还复用）
  → 严格按序哈希（整文件 MD5 + 逐片 MD5，保证与顺序下载一致）
  → 上传线程并发写天翼（每片取址 + 重试）
```

- 下载与上传时间重叠，总耗时 ≈ max(下载, 上传)；
- 分片一就绪立即上传；命中云端已有数据时走秒传（只免传输，不免 CAS 生成）；
- 上传 / 下载停滞由看门狗监控，超过 `Q2T_STALL_TIMEOUT`（默认 60 秒）中止并重试；
- HTTP/1.1（禁用 HTTP/2）：每个请求独立连接，避免单条被限速的连接拖垮全部；校验 `Content-Range` 起点，服务器忽略 Range 时自动跳过 offset。

### 重试与冷却

- 下载分块：三态重试（429/5xx 视为瞬时，4xx 视为永久）+ 抖动退避 + 过载自动降低并发，单块最多 3 次；
- 上传分片：独立重试，最多 3 次；
- 文件级：最多 5 次重试，退避 `2s → 6s → 15s → 60s`；每次重试前丢弃可能卡死的连接并重新获取下载直链（直链有有效期）；
- 全部失败则该文件报错跳过，进入 10 分钟冷却（监控模式下不反复撞墙），冷却结束自动重试；
- 日志不截断真实错误（可看到 `net/http: timeout awaiting response headers` 等原因）。

### 自适应配速

默认开启：无固定下载限速时，全局下载速率自动跟随 `1.3 × 总上传速率 + 1 MiB/s`（上传爬坡期保底每活跃文件 2 MiB/s），让下载只领先上传一步，避免把上传带宽饿死。

- 设置 `Q2T_DOWN_LIMIT_KBPS` 后固定限速生效，自适应配速停用；
- 设置 `Q2T_DOWN_PACE=0` 可关闭自适应配速。

## 内存与三档缓冲

分块缓冲与片块缓冲统一走 `hybrid_cache` 三档：

1. 小数据走纯堆内存；
2. 超过守护阈值走 mmap；
3. 超过预算落盘到 `Q2T_TEMP_DIR`（默认 `DATA_DIR/spill`，数据卷为真实磁盘；容器 `/tmp` 可能是 tmpfs，溢出到那里仍占内存）。

块用完立即归还复用，临时文件传输结束即删，启动时清理上次异常退出残留的孤儿文件。内存有硬上限，不会因预取加深而 OOM：

- `Q2T_MEM_BUDGET_MB`：每文件内存预算（默认 64 MiB），超出自动溢出；
- `Q2T_MIN_FREE_MEM_MB`：系统可用内存底线；未设置时自适应取可用内存的 1/3（夹在 16~256 MiB）；
- 内存估算 ≈ 内存预算（按活跃文件数）+ 下载器 `并发 × 10 MiB`（约 30 MiB）等开销；
- `Q2T_MEM_LOG=1` 每 30 秒打印堆内存，便于排查。

### 小内存主机（≤ 1 GB RAM）

传输高峰时应用匿名内存可达 ~400 MB，无 swap 的 1G 机器可能被内核全局 OOM Kill（运行记录出现「程序重启，运行中断」，`docker logs` 无报错）。启动时若检测到可用内存 < 512 MB 且无 swap，日志会输出 WARN。

三选一：

1. **加 swap（推荐）**：

```bash
fallocate -l 1G /swapfile && chmod 600 /swapfile && mkswap /swapfile \
  && swapon /swapfile && echo '/swapfile none swap sw 0 0' >> /etc/fstab && free -m
```

   - `fallocate` 报错可改用 `dd if=/dev/zero of=/swapfile bs=1M count=1024` 后从第 2 步继续；
   - 可选 `sysctl -w vm.swappiness=10`；
   - 回滚：`swapoff /swapfile && rm /swapfile && sed -i '\#/swapfile#d' /etc/fstab`。

2. compose 设置 `Q2T_MIN_FREE_MEM_MB=64`，让缓冲真正使用内存而不是全部落盘；
3. 任务「并行文件数」降到 2~3；或在「设置 → 传输与性能」调小内存预算。

## 断点续传

- 每个文件一个检查点：`DATA_DIR/checkpoints/<sha1(源路径|大小|修改时间)>.json`，几十 KB，包含上传会话 id、已接受分片前缀、哈希中间态（`HasherSnapshot`，按已接受分片截断）与洗码计划；
- 每个分片被 189 接受后原子更新（临时文件 + rename）；传输成功立即删除；7 天未更新由启动清理任务移除；删除任务时一并清理；「从头开始」按任务源目录作用域清理；
- 续传流程：读取检查点 → 校验源文件未变（大小 / 修改时间）→ 尝试 `RestoreUploadSession` 复用 189 会话 → 跳过已接受分片，只重传未完成部分；
- 会话失效兜底：若 189 侧返回会话/分片已作废，丢弃检查点并自动回退全量重传（日志出现「断点会话已失效」/「丢弃检查点后重试」），不牺牲正确性；
- 洗码计划必须跨重试复用（时间戳尾巴变了已传分片全部作废），检查点中保存 `WashPlan`，续传时沿用；
- 调度层：单文件「停止」进入 `paused`（留在进行中页签、不占并发名额），「续传」通过调度器 `resumeCh` 重新投入；总任务「停止」后自动触发暂停，进行中/暂停中的文件转为 `resumable` 写入 `run_items` 并进入工作台「可续传队列」（保留文件进度与已接受分片提示），等待中未开始文件保持 `canceled` 进入「其他」；任务停止且存在检查点或最近运行含 `resumable` 文件时即显示「续传/从头开始」；「续传」新建运行记录、清除暂停标记并恢复调度，文件队列自动切回「进行中」。

## 跨设备追更接口与外部源清理

- 传输模块 `/api/integration/v1/*` 使用设置页生成的集成 Token（Bearer，常量时间比较）：`health`、`jobs`、`progress`（PUT/DELETE/GET）。
- `external_progress` 表按 `external_id` 保存追更任务上报的进度；任务勾选 `external_gate` 时，传输模块不再在 CAS 后删除源文件。
- 收到 `complete` 上报后，转存模块 trigger 传输模块受控清理：只删除 `done` 表中存在且大小/修改时间匹配的源视频，再自底向上删除无视频/无子目录的文件夹；源任务根目录永不删除。
- 旧版豆瓣/TMDB 元数据识别与季完结门控已从传输模块移除；普通任务只保留 CAS 后删除源与逐层删空目录的确定性行为。
- 转存模块独立使用 TMDB API（搜索、季列表、图片代理），TMDB Key 保存在转存模块自己的数据库；工作台设置支持 `TMDBAPIBase`/`TMDBImageBase` 替代地址（中转/镜像，如 `https://api.tmdb.example/3`、`https://image.tmdb.example/t/p`，留空用官方地址，保存时校验 http(s) 格式）；网络代理独立为全局 `Config.Proxy`（`url`、`useForTMDB`、`useForTelegram`），仅 TMDB 与 Telegram 资源搜索按勾选使用，旧 `metaProxy` 在加载时自动迁移为全局代理并开启 TMDB 勾选，网站/QQ 资源来源始终直连。

## 转存追更与批量重命名

- 夸克分享接口：`POST /share/sharepage/token` 换 stoken、`GET /share/sharepage/detail` 分页列目录、`POST /share/sharepage/save` 转存并轮询 `/task` 取 `save_as.save_as_top_fids`；目录自动创建用 `POST /file`（逐级），重命名用 `POST /file/rename`；分享接口使用 `drive-pc.quark.cn`。
- 分享链接解析（v0.8.5）：`quark.ParseShareURL` 先剥离 `#` 后网页路由再解析，`https://pan.quark.cn/s/<id>#/list/share/<32位目录ID>` 与 `#/list/share` 等价，不再把 Hash 中的 32 位 ID 误当旧版 `PdirFID`（旧版路径式 FID 仍兼容）；分享选择器父/子目录独立勾选（无 covered 联动），后端把每个显式勾选目录作为路径根：不保存所选目录自身和未勾选父路径，所选目录内未勾选的子目录整棵跳过，显式勾选的内部子目录保留相对路径，编号目录仍映射到 `Season N`。
- 转存任务（`internal/share`）：按 `share_tasks` 表配置间隔调度（类似同步任务 watch loop），每次递归遍历分享、按扩展名筛选、用 `share_saved(task_id, src_fid)` 去重；根目录只有一个文件夹时自动展开；目标目录按子目录镜像自动创建，保存后按命名规则重命名并记录实际文件名；已有同名目标文件跳过；支持立即检查、停止、重置记录、失败状态记录。
- 重命名（`internal/rename`）：`Rule.ApplyWithContext` 对文件名主体做正则替换并展开模板变量，默认补回原扩展名；`{seq}` 在追更任务中从已转存数量继续递增。追更任务中 `{title}` 优先取 TMDB 标题，其次任务名称，为空时回退文件名/目录/字幕组识别标题；`{original_title}` 优先 TMDB 原名，否则保留识别原名。`{year}` 优先级为：TMDB 选中条目年份 > 文件名/目录解析年份；`renameInfoForTask` 用 `TmdbYear` 覆盖解析年份，`rename.Context.TMDBYear` 在模板解析时也优先于 `info.Year`。追更任务勾选 `ignoreYear`（`share_tasks.ignore_year`）时，通过 `renameInfoForTask` / `renameTMDBYearForTask` 在重命名上下文中把识别年份与 TMDB 年份均置 0，`{year}` 为空且 `{if:year}` 不渲染（即使来源目录名带年份也忽略）；任务名本身含年份时 `{title}` 仍自然输出任务名中的年份。


## 媒体识别、模板社区与追更快照

- `internal/media`：规范化（全角/控制字符）→提取季集/日期/年份/质量/发布组/特别篇标记→标题剥离与目录回退→媒体类型打分（tv/movie/variety/anime）→输出结构化 `Info` 与置信度。
- `internal/rename`：统一模板解析器支持 `{title}` `{year}` `{season:02}` `{episode:02}` `{episode_end:02}` `{date}` `{media_type:zh}` `{part}` `{quality}` `{release_group}` 等、`{if:变量}...{/if}` 条件块、`{{`/`}}` 转义、`{{var|default}}`?（通过 `:format|fallback` 写法）和旧变量/`$1` 正则捕获兼容。
- 模板社区：`rename_templates` 表，内置四类模板只读，可复制/自定义/导入导出；追更任务保存 `template_id`，临时模板字段（`rename_pattern/rename_template`）优先级最高；模板删除时引用任务回退。
- 失败队列与人工处理：`runFileQueueWith` 对最终失败文件保留 `failed` 状态并在本轮等待人工决策（有失败文件时任务不结束）；`POST /api/jobs/{id}/files/retry|abandon`（集成接口同名）及工作台代理 `/api/transfer/jobs/{id}/files/retry|abandon` 分别触发队首重试（`retryQueue` 优先于原等待队列、清除冷却、复用断点）与放弃（状态 `abandoned` 进入其他页签、`ignored_files` 记录路径+大小+修改时间，后续扫描跳过直到源文件变化；`ClearDone`/删除任务清理该记录）。重试/放弃 UI 均使用统一确认弹窗，不恢复单文件停止/续传按钮；任务停止且存在检查点或最近运行含 `resumable` 文件时工作台显示「续传」「从头开始」并按 `mode=resume|fresh` 调用运行接口。重置记录通过集成接口 `POST /api/integration/v1/jobs/{id}/forget` 与工作台代理 `/api/transfer/jobs/{id}/forget` 调用 `ClearDone`（运行中拒绝）。
- 媒体识别：`media.Recognize` 先规范化全角字符以及 `·`/`・`/`•`→`.` 分隔符，音频 token 同时兼容 `DDP5.1.Atmos` 与 `DDP5.1 Atmos`（输出 `AudioTag=DDP5.1.Atmos`），再提取标题/年份/季/集/范围/日期/画质/发布组；无明确集数标记时识别独立裸数字（标题后或开头无剧名），多裸数字过滤年份、画质/位深/编码及音频声道数字后取画质/发布信息前最后一个有效数字，连续数字槽位不进入标题，`08-09`/`08~09` 为集数范围；裸数字不推断季，季来自编号目录、Sxx/第N季/Season N、目录名或剧集默认第 1 季。模板预览 `{title}` 不读取模板名称，仅可用独立「预览任务名」模拟任务标题覆盖。
- 编号映射：`selected_items.number` 全局唯一，转存遍历时跟踪最近编号祖先，编号目录目标路径重置为 `Season N`（顶层平铺），子编号目录内容从父编号目录排除；识别/编号结果写入 `share_saved.season/episode`，进度按 `(季,集)` 去重、多季总集数叠加；检查时对账保存目录中的既有视频以补计历史转存。
- 追更快照：`follow_snapshots` 保存不可变 JSON（任务、目录编号、TMDB 季快照、进度、文件清单），完成状态转变时自动/手动生成；删除追更任务只删除配置，保留快照、已转存记录和清理日志。
- 分享链接失效：`share_tasks.link_invalid/link_invalid_reason/link_invalid_at` 持久化失效状态，检测跟随定时/立即/首次检查；失效条件为夸克返回链接失效类错误、所选链接目录为空、或超过 `max_update_days`（默认 10 天）无新转存；`last_new_at` 在首次创建与每次新增转存时更新，失败记录/日志保留；卡片显示相对更新天数（今天 / N 天前），编辑更换链接保存后重置基准并清除失效。
- 工作台弹窗：`showModal`/`hideModal` 维护统一弹窗栈并按打开顺序动态设置 z-index，嵌套弹窗（目录选择器→文件夹名称、追更任务→内容/目录选择器、任务→远程目录、任意弹窗→确认）不再依赖 DOM 顺序；Esc/遮罩只关闭最上层。新建追更任务时清空上次 TMDB 搜索 DOM 与状态；目录选择器新建文件夹成功立即置顶并在接口刷新后保持首位。
- 工作台文件队列：从传输模块迁移到工作台任务卡片，运行中读取聚合任务的 `live.files`，已结束任务通过 `/api/transfer/jobs/{id}/runs?nodeId=` 取最近运行 `items` 并缓存；多节点用 `nodeId:jobId` 复合 key；每个任务每个页签独立分页（默认每页 10，可选 10/20/50/100，页码钳制，持久化 `q2s-queue-page-size`），轮询保持页码/页签/滚动位置。传输模块不再提供任务监控页面。
- 追更门控：追更任务不再手工绑定节点任务；工作台通过节点 `/api/integration/v1/jobs` 按保存目录自动匹配开启 `externalGate + deleteSource` 的夸克任务，按季/电影/文件模式生成 `source_cleanup_tasks`（分享/节点/任务/季/目录去重），后台执行 `/api/integration/v1/jobs/{id}/cleanup-source`。自动清理以门控 CAS 进度达到 100% 为触发条件（不再依赖追更 `ShareSaved` 进度完成）：TV 按季查询 `/gate-progress`，`casDone >= expected`（卡片 CAS 进度 100%）时建任务；电影 CAS 完成即建任务；文件模式全部源视频有 CAS 即建任务。节点侧 `CleanupSeasonSource` 仍只删除已有 CAS/完成记录的文件并逐层清理空目录，源根目录保护不变。清理全部成功后，工作台更新或创建该追更任务的归档快照（记录 `cleanupStatus=success`、删除文件/目录数），设置 `share_tasks.archived_at` 并隐藏出追更列表、停止调度，快照/已转存记录/清理日志与任务配置保留；阻塞、失败或部分成功不归档并继续展示/重试。`source_cleanup_tasks` 遗留 `running` 任务在启动时以及超过 15 分钟租约时自动恢复为 `pending` 重试；单任务清理使用独立 10 分钟超时；`executeCleanupTask` 异常退出也会回写可重试状态。手动标记完成经风险确认后以 `force=true` 跳过集数校验，仍只删已有 CAS 文件。节点离线/失败保持可重试，30 秒后台对账/重试；重新追更与删除追更任务取消未执行清理，已成功清理不回滚。节点侧 `/gate-progress`（v0.9.2）扫描天翼目标目录 `.cas` 文件并按剧集身份索引（`internal/syncer/gate_cas.go`，复用 `episodeCASKey`；电影按同名主干），与 `done` 记录、当前源视频覆盖合并去重：已有目标 CAS 即使缺少 `done` 也计入 `casDone`，同集多版本只算一集；源目录已清理时合并目标 CAS 与 `DoneUnder` 记录回退统计；`CleanupSeasonSource` 使用同一目标 CAS 索引匹配并回填 `done` 记录，保证卡片进度与清理校验一致；跳过已有 CAS 分支对门控任务加 `!ExternalGate` 保护，门控释放前任何分支不删源。旧 `/progress` 保留兼容但不再触发清理。
- 本地运行：工作台 `go run ./cmd/189pic-workbench`（默认 9697 / `./data-bench`），传输模块仍为 `go run .`（9696 / `./data`）。账号分开管理：工作台「账号管理」只维护 `local_quark`（转存追更，不再自动生成空的本地默认占位账号；追更任务只列实际账号并保存具体 ID），各传输模块自带「账号管理」页维护本节点 `quark`/`tianyi` 多账号（天翼添加仅需名称/备注，认证通过扫码登录完成）；`cloud_accounts.is_default` 标记每类默认账号，`SetDefaultCloudAccount` 事务切换、删除默认自动提升；工作台创建传输任务时只读代理节点账号列表并选择节点账号。传输模块设置页不再配置网盘凭证、洗码与传输性能；洗码尾巴长度在工作台设置保存并通过集成接口 `/api/integration/v1/settings/wash` 同步到各节点，任务级 `wash_enabled` 控制是否洗码（新建默认开启）。传输与性能在各节点独立配置，工作台通过 `/api/nodes/{id}/transfer-settings` 代理节点集成接口 `/api/integration/v1/settings/transfer`；传输任务自身 cron 优先于全局 cron。

- 重复优先级（`internal/dedupe`）：全局配置保存于 `Config.DedupePriority`；同目标目录、重命名后同主干文件始终归为一组只保留一个。大类固定 质量＞字节＞扩展名；质量小类扩展为 分辨率/HDR/位深/片源/视频编码/帧率/音频编码/音频声道/版本/修正标记/发布组，`order` 与各组别名标签（`/` 分隔同义别名共享同一排名）均可拖拽排序；旧 6 类配置自动补齐新小类且保留原顺序；匹配前去除扩展名并按 token/连续别名序列归一化匹配；字节支持 desc/asc；任务勾选 `IgnoreExtension` 时跳过扩展名大类，否则按扩展名标签顺序比较；全部相同随机保留。已转存记录按 DstPath 相对目录与 SavedName 主干生成去重键，跨检查跳过同前缀变体；目录模板按完整目标相对路径分组，质量比较基于原始文件名。
- 模板与媒体：模板支持 `{标签}`、数字补零/字符串 upper/lower/日期/zh 格式、`|默认值`、条件 `{if:var}` / `{if:var~text}` / `{if:var!~text}`、目录路径与 `{{`/`}}` 转义；集数范围解析仅接受明确范围写法 `S01E01-E02`/`S01E01-02`/`E01-E02`/`08-09` 等并带数字边界，`2160p`/`1080p` 等不会误判为结束集；裸 `DV`/`DoVi` 识别为 `DV`，支持中文等 Unicode 尾部发布组（排除技术/范围后缀）；媒体识别包含分辨率、片源、视频编码、位深、HDR、音频编码/声道、版本、修正标记及尾部发布组；内置模板按名称幂等补齐（电影/剧集/动漫/综艺规格模板及原有标准模板，均不含目录路径；手动模板仍支持 `/` 创建目录）。
- 调度：追更任务支持 `trigger_mode=interval|cron`，使用与传输模块相同的 cron 解析器；新建追更任务保存后立即异步触发首次检查，编辑保存不自动触发。
- 重新追更：`reopen_pending=1` 时进度保留但完成态强制为等待新集（黄色 99% 上限），检查到新转存文件后清除；重置转存记录清空 share_saved 并清 manual/reopen 状态，下次检查重新对账目标目录恢复已有文件进度，归档快照保留。

- 全局 cron：转存模块配置 `GlobalCron`，仅作低优先级兜底（旧任务 `trigger_mode=global` 或任务自身 cron 为空时使用，否则回退间隔模式）；新建/更新任务只接受 `interval`/`cron`；`NormalizeCron` 支持 5/6 段、`?`→`*`、`@descriptor`、7 段年份为 `*`/`?` 时忽略；非法表达式接口/输入框内提示。
- 重新追更 `ReopenTask`：核对 Quark `savePath` 与每条 `share_saved` 的 DstPath/SavedName；目录缺失重建并清空记录，文件缺失删除对应记录，保留仍存在的文件记录；设置 `reopen_pending=1` 后立即检查只补缺失文件并重新转存；普通检查也会在保存根目录缺失时重建并清空失效记录。

- Docker 三镜像：`Dockerfile.transfer` 构建传输模块 `miuior/189pic_transfer`（端口 9696，容器 `/data` 挂载 `./data:/data`）；`Dockerfile.bench` 构建工作台 `miuior/189pic_bench`（端口 9697，容器 `/data-bench` 挂载 `./data-bench:/data-bench`）；`Dockerfile.emby` 构建 emby 模块 `miuior/189pic_emby`（端口 9999/6666，容器 `/data-emby`、`/emby-strm` 挂载 `./data-emby`、`./emby-strm`）。三镜像相互独立，可单独部署或同机组合；CI 分别构建并烟测 `/healthz`（emby 同时检查管理端口与客户端反代端口），Release 标签矩阵推送 `latest`、`vX.Y.Z`、`sha-<短提交>` 双架构镜像。
- emby 起播优化（PlaybackInfo 改写/异步清理/预热预读）：6666 代理拦截 Emby/Jellyfin 的 `/Items/{id}/PlaybackInfo`（兼容 `/emby` 前缀、`/Users/{uid}/Items/{id}`、`/Videos`/`/Audio`），对可直接播放的 `MediaSources` 仅将 `Path`/`DirectStreamUrl` 改写为 `{PlayBaseURL}/play/{token}`（`SupportsDirectPlay=false`/`SupportsDirectStream=true`/`Protocol=File`/`IsRemote=false`），只读、转码/HLS/异常 JSON 原样透传；token 优先用响应中的路径本地查库（`ResolveResourceByEmbyPathInDirs`）或条目缓存，缺失才走原 Emby 探测（所有候选 URL 并发探测并共用 1.8 秒短预算，用户 Id 并发解析并缓存 30 分钟）。`PlaybackService` 的临时文件删除+清回收站改为后台队列异步执行（不阻塞 302、不保留复用临时文件，`WaitCleanup` 供测试等待），播放日志记录总耗时、resolve/play 与各阶段耗时。播放第 N 集后异步预热同目录第 N+1 集直链（10 分钟去重、不递归），后台每 30 秒预读 pending 资源的 `.cas` 元数据，并低优先级调用 Emby 最近条目 `PlaybackInfo`（`IsPlayback=false`、`EnableTranscoding=false`）做 MediaInfo 预探测。
- emby 整理本地优先与手动整理：自动整理先用文件名/目录/根目录解析的标题、年份、类型、季集立即生成硬链接（分类先落到规则兜底“其他剧集/其他电影”或自定义无条件规则，模板中 `{if:tmdbid}` 自动省略），随后把记录以 `tmdb_enrich` 队列在后台完成 TMDB 搜索/详情补全（5 秒后开始，失败按 10s/30s/2m/10m/30m 重试最多 5 次）；补全成功后更新元数据/分类并在路径变化时自动重链与刷新 Emby，失败或同名歧义只保留本地整理结果并记录提示，不回滚硬链接；已补全记录（`tmdb_id>0` 且 `tmdb_title` 非空）再次整理直接复用已保存元数据不重复请求 TMDB；本地缺少标题或剧集季集时才回退同步 TMDB 查询。手动整理（`manual-match`）季/集改为可选覆盖：留空使用文件名/目录解析出的季集，填写才覆盖；可不选 TMDB 直接按本地标题整理，TMDB 详情失败时可用所选标题/年份快照继续；新增 `POST /api/organize/batch-manual-match` 支持勾选 tokens 或 selectAll 筛选结果批量手动整理（共用 TMDB 选择/本地标题/分类与可选统一季集覆盖，留空则逐条用各自文件名季集，preview 模式只返回预览），整理记录页新增“批量手动整理”弹窗。
- emby 媒体路径与整理识别：6666 查询 Emby Item Path 时同时尝试 Item.Path 与 MediaSources 路径（支持直接识别 `/play/{token}` URL），并匹配 `STRM_DIR` 原始路径与 `ORGANIZED_DIR + organize_records.target_rel` 整理路径（支持 `EmbyPathMap` 前缀映射和唯一目标路径后缀匹配）；整理路径变化且开启自动刷新时调用 Emby `/Library/Refresh`。Emby 4.9+ 移除了 `GET /Items/{id}` 单条路由，模块改用 `/Users/{UserId}/Items/{id}`（从 `/Users`/`/Users/Public` 解析用户 Id），起播优先读取 `/Items/{id}/File` 的 STRM 原文直接解析 `/play/{token}`（快速通道，跳过详情查询），失败才走详情多路查询（同 token 组内 URL 并发探测），再回退更宽的 STRM 探测路由；用户 Id/详情/STRM 探测统一 2 秒短超时。TMDB 支持 `TMDBAPIBase`/`TMDBImageBase` 替代地址与结构化代理 `ProxyConfig{URL,UseForTMDB}`（旧 `TMDBProxy`/`TMDB_PROXY` 加载时自动迁移）。6666 默认开启严格 302 模式 `embyStrictStream=true`：未匹配 CAS 流请求返回 502 不回退 Emby，HLS/转码请求（`.m3u8`/`hls1` 等）直接拦截报错；管理页「播放日志」页签通过 `/api/playback/logs` 轮询显示内存最近 500 条请求路径、ItemID、Emby 候选路径、Token 来源、匹配结果和回退原因（敏感查询参数打码），关闭开关后恢复回退代理。整理 TMDB 识别搜索不向 TMDB 传年份过滤，先按标题/类型取完整候选，再本地按文件名、文件夹及有意义的监控根目录年份精确匹配；再按 `meta.NormalizeTitle` 标题精确匹配过滤（同名不同剧不误判，精确为空回退原年份逻辑），同名同年仍有多个候选才转人工确认，并提示候选年份/TMDB ID。
- 工作台转存追更拆分重组：`share_tasks.reorg_json` 持久化 `{enabled, rules[{fromStart,fromEnd,toSeason,toStart}]}`；规则按文件名解析出的原集数匹配（不区分原季号），`新集 = toStart + (原集 - fromStart)` 保持缺集断层不压缩，支持多集偏移与 `toSeason=0` 特别季；命中规则的文件放入 `Season %02d` 目录（`Season 00/01/02`），模板路径含 `/` 时由模板路径控制不重复嵌套；启用且未选模板/临时模板时自动使用 `{title}.S{season:02}E{episode:02}.{ext}` 默认模板；校验原区间/同季目标区间不重叠；`share_saved` 与追更进度记录映射后的季集。`rename` 模板变量 `{season}`/`{season_episode}` 支持 `Season 00`（`S00Exx`）。
- emby 整理记录删除：整理记录页支持单条删除（`POST /api/organize/records/{token}/delete`）与批量删除（`POST /api/organize/batch-delete`，支持 tokens 或 selectAll+现有筛选）；级联删除整理硬链接与空目录、原始 STRM 与空目录、`organize_records`/`organize_queue`/`resources`/`resource_overrides`/`resource_identity_overrides`/`blocked` 和直链缓存，保留云端 `.cas` 文件不调用天翼删除；保持目标 inode 校验防误删外部修改文件；开启自动刷新时删除后刷新 Emby。下次扫描遇到同一 CAS 按现有机制重建。
- emby 资源 / STRM 批量删除与统一弹窗：资源页支持多选（当前页复选框、`全选筛选结果`、清空选择）并调用 `POST /api/resources/batch-delete-strm`（`tokens` 或 `selectAll` + `q/path/scope/status/category` 筛选）批量执行现有 `DeleteSTRM` 级联语义（删除 STRM/空目录、整理硬链接/空目录、资源/整理记录与队列、token 覆盖，保留天翼 CAS 与 CAS 维度手动 TMDB 匹配，下次扫描自动重建），批量逐项返回 `deleted/failed/errors` 并在开启自动刷新时刷新 Emby。emby 前端移除全部原生 `confirm`/`prompt`，改为自绘 Promise 风格 `uiConfirm`/`uiPrompt` 弹窗（危险操作红色按钮、要点明细、ESC/遮罩取消、回车确认、输入校验），并统一美化整理/扫码/目录选择弹窗、遮罩模糊、动效、移动端适配与 toast 动画。
- 备份还原（`internal/backup`）：导出以 SQLite `VACUUM INTO` 生成一致快照并打包 zip（`manifest.json` 含格式版本/模块/版本/时间/DB SHA-256 + `data.db`）。导入校验 zip 条目白名单、模块匹配、校验和、`PRAGMA integrity_check`、必要表与配置 JSON，并以 `store.Open` 对暂存副本执行 schema 迁移校验；生成 `DATA_DIR/backups/pre-restore-*.zip` 安全备份后写入 `restore-pending.json` 与暂存库。进程收到重启请求后优雅关闭 HTTP、关闭 DB/日志并 `syscall.Exec` 自身（Docker 由 restart 策略拉起）；下次启动在 `store.Open` 前由 `ApplyPendingRestore` 原子替换 `data.db` 并清理 WAL/SHM。备份范围覆盖 settings/config、账号、任务、运行/完成/忽略记录、模板、快照、清理队列、WebDAV 配置；不含日志、checkpoints、spill。还原后随机会话密钥重建且管理密码以备份为准，需要重新登录。
- WebDAV 定时同步：`internal/backup` 内置轻量 WebDAV 客户端（Basic Auth、`PROPFIND Depth:1` 列目录、`MKCOL` 逐级建目录、`PUT`、`MOVE` 原子改名/失败回退直接 PUT、`DELETE`、保留份数按模块前缀清理），配置持久化在 `Config.BackupWebDAV`（密码不 API 回显，留空保持）；两个模块各自启动独立调度器，支持间隔（默认 1440 分钟）与 5/6 段 cron，手动「立即同步」与定时同步共用 `syncRunning` 原子锁避免并发；同步状态（时间/成功失败/文件名/错误）持久化并在页面展示，定时同步失败不影响本地数据。

- 工作台运行记录与传输模块精简：传输模块新增集成接口 `GET /api/integration/v1/logs?runId=&since=`（日志增量）、`POST /api/integration/v1/jobs/{id}/forget`（重置记录）；工作台代理 `/api/transfer/jobs/{id}/logs`、`/api/transfer/jobs/{id}/forget`。工作台任务「运行记录」弹窗支持运行列表选择、运行汇总、实时进度/总下载总上传速度/ETA、文件明细（大小/平均速度/秒传/说明）与日志增量刷新（运行中约 2 秒轮询，关闭弹窗停止）；任务卡片与顶部汇总展示聚合 `live.downSpeed/upSpeed`。传输模块 UI 移除运行记录页/弹窗及概览「正在运行/最近运行」，仅保留容量、运行概况统计、网络测速、账号管理、设置与备份还原。
- 传输快照：`transfer_snapshots` 表仅在运行有成功传输文件（`run.OK > 0`）时保存不可变快照（任务配置、运行汇总、文件明细 JSON + 摘要字段）；失败/取消/仅跳过/空运行不生成快照；`DeleteJob` 保留已有快照且不再合成删除前配置快照。集成接口 `GET /api/integration/v1/snapshots`、`GET/DELETE /api/integration/v1/snapshots/{id}`、`POST /api/integration/v1/snapshots/batch-delete`（`ids` 批量删除）；工作台代理 `/api/transfer/snapshots`（指定节点或全部节点聚合并附带 nodeId/nodeName）、详情/单条删除与 `POST /api/transfer/snapshots/batch-delete`（按 nodeId 分组并发批量删除，返回逐节点结果），工作台「传输快照」页签支持节点筛选、查看详情、导出 JSON、单选/全选多选、带统一确认弹窗的单条与批量删除。
- 模板可选开关：`rename_templates.enabled` 默认 0（存量迁移一次性默认取消勾选），`PUT /api/templates/{id}/enabled` 允许内置与自定义模板切换；内置内容仍不可编辑/删除；新建追更任务仅可选 `enabled=1` 模板，编辑已有任务保留已停用的原模板引用（服务端拒绝新建/切换至停用模板）。

- 聚合资源搜索（v0.9.0，借鉴 PanSou）：移除 QQ 频道与 HTML/RSS/JSON 网站来源，仅保留 Telegram 公开频道。`internal/resource` 的 `Service.Search` 对启用频道并发请求 `t.me/s/{channel}?q={query}`，解析标题、正文、标签、图片、发布时间、多个夸克链接与提取码；按关键词严格相关性过滤（多 token 全匹配且至少一个命中标题/或整词命中；可选 `include`/`exclude` 词过滤），按分享 ID 去重合并来源并按相关度+发布时间排序；结果按关键词+频道集合缓存 60 秒，`refresh=true` 强制刷新，单频道失败隔离返回统计。`Service.SetProxyResolver` 仅 Telegram 按全局代理勾选使用代理；旧非 Telegram 来源不参与搜索且 API 拒绝新增强制类型；接口：`GET/POST /api/resource/sources`、`PUT/DELETE /api/resource/sources/{id}`、`POST /api/resource/sources/{id}/test`、`POST /api/resource/search`；工作台「资源搜索」仅保留 Telegram 频道管理（支持批量添加）、频道筛选、包含/排除词、刷新搜索、结果统计、复制链接与「新建追更任务」预填。追更卡片海报改为 `object-fit: contain` 完整显示 2:3 比例，桌面卡片网格固定 4 列，1280/900/600px 断点分别降为 3/2/1 列。
- 登录与接口容错（v0.8.4）：夸克 `internal/quark` 对齐 OpenList Cookie 模式，仅在响应中吸收并持久化 `__puus`/`__pus`（保留其他 Cookie，回调在锁外执行），只读请求（GET 与 token/download）统一最多重试 3 次、短退避 300/800/1500ms，`APIError` 区分临时错误与确定性鉴权错误；天翼 `internal/cloud189` 对齐 OpenList 189pc，`refreshSession`/`refreshToken` 支持临时错误重试与 token 轮换持久化，`InvalidSessionKey`/`userSessionBO is null` 自动恢复、`UserInvalidOpenToken` 触发刷新，临时错误不触发重新登录、不清空旧 token，`keepAlive` 失败尝试 `RecoverSession`。账号测试成功清除错误，临时失败保留上次正常状态并标记 `unreachable`/最近错误；追更检查临时失败保留上次成功徽标并记录「本次检查暂时失败（已保留上次成功状态）」，`CheckNow` 与后台检查共用运行锁。分享扫描匹配所选目录同时按 FID 与规范化路径（兼容单根目录展开后的带/不带根前缀路径），所选内容完全未匹配返回「所选目录不存在或分享内容已变化」而非空链接；分享/网盘目录浏览 `cachedBrowseJSON` 提供 30 秒缓存与 singleflight（`refresh=1` 强制刷新、目录创建/重命名清理缓存）；夸克大目录 `List` 按 `_total` 并发分页（最多 4 并发），前端 `api` 支持超时取消、目录/分享选择器请求序号防竞态并提供超时重试。
- 工作台主题：`internal/shareweb/ui/index.html` 在 CSS 前用内联脚本读取 `localStorage['q2s-theme']`（无记录时跟随 `prefers-color-scheme`）设置 `data-theme`，顶部 `#themeToggle` 切换并持久化；传输模块继续使用独立 `q2t-theme`，两模块主题互不影响。
- 模板别名与校验：重命名引擎 `canonicalVar` 支持 `{video_format}`→`resolution`、`{codec}`→`video_codec`、`{audio}`→`audio_codec`、`{audioTag}`→`audio_tag`（及驼峰别名）；支持 `{platform}`（HMAX/NF/DSNP 等流媒体平台）与 `{audio_tag}`（如 DDP5.1.Atmos）；`EnsureBuiltinTemplates` 先 `Rule.Validate()` 所有内置模板（全部为不建目录、只输出首集、不含 CAS 条件的文件名模板），并按名称修复已存在内置模板内容（保留 enabled 勾选状态）；复制模板同样走 `validateTemplateInput` 校验。模板复选框默认未勾选，存量库通过 `settings.template_enabled_default_v1` 一次性置 0。
- 同名 CAS 与队列预过滤：`cas.Stem/SameName` 去掉 `.cas` 与最后一段视频扩展名后比较主干（同目录 `a.mp4.cas`、`a.mkv.cas`、`a.cas` 互为同名 CAS，大小写不敏感）；`execute` 在 `initFiles` 前调用 `prefilterCompletedFiles`，已存在 `done` 记录或目标同名 CAS（`skipExistingCAS` 开启时）的文件直接跳过并标记 ledger/CAS，不进入等待中/进行中队列；门控任务保留源文件，非门控 `deleteSource` 任务仍删除已完成源文件；`processFile` 的跳过分支同步使用同名 CAS 匹配并写入 skipped 运行明细。
- 剧集级 CAS 匹配（v0.9.1）：仅外部追更门控任务（`ExternalGate=true` 且 `SkipExistingCAS=true`）启用；`episode_cas.go` 用 `media.Recognize` 生成「规范化剧名 + 季 + 集（+ Part）」键，同目标相对目录已有同剧集 CAS 时跳过不同清晰度/编码/发布组变体，并同步用于预过滤、`processFile` 与持续监控 `checkWatchWork`；同批待处理同集变体在门控预过滤中去重；特别篇、多集范围、无法识别为剧集的条目回退同名 CAS；电影始终不进入剧集索引。普通任务（`ExternalGate=false`）仍只用同名 CAS，同集多版本可分别生成 CAS 并各自完成删源，全部完成后逐层清理源目录不受影响。
- 追更进度对账（v0.9.1，v0.9.3 调整）：检查成功后在保存目录递归扫描符合任务扩展名的视频并写入 `share_saved`（合成源键 `target:<相对路径>`，按目标路径去重；已有的旧记录按目标文件名回填缺失的季/集），使任务创建前、换链前或未留记录的历史转存也计入进度与上报；重置转存记录后下一次检查重新对账恢复进度，`seasonTargetPath` 无该季保存记录时回退到任务 `SavePath`，避免 CAS 进度显示 0；扫描失败保持原记录。
- 追更页面加载与门控状态（v0.9.3，v0.9.4 调整超时）：`GET /api/shares` 仅返回本地任务/已转存/进度/清理状态，不再等待远程节点；新增 `GET /api/shares/gate-status` 返回门控匹配、CAS 进度与 `transferring`，供前端先渲染本地卡片后异步合并。节点任务列表缓存 6s、单节点超时 4s，`/gate-progress` 缓存 8s、并发查询且超时 10s（v0.9.2 起节点需扫描源目录与目标 `.cas`，1.5s 会误超时清零），单请求合并（singleflight）、节点失败保留上次成功缓存，超时/取消不写负缓存，无缓存失败仅短节流 1s；手动检查/重置/编辑/清理与节点变更失效相关缓存。节点 `GateProgress` 并行执行源目录扫描与天翼目标 CAS 扫描以降低延迟。`/api/shares/gate-status` 总超时 20s、前端超时 25s。仅 `matchGateJobs` 匹配到的外部追更门控任务 `live.files` 含 `running`/`paused` **且该文件完整路径（`SourcePath + file.path`）位于当前追更任务 `SavePath` 下**时 `transferring=true`，卡片/列表显示橙色「正在传输」；同一门控任务覆盖多个剧集时只标记对应追更卡，普通传输任务不触发。前端 `loadShares` 先本地渲染再异步补齐门控状态、请求序号防乱序、在途请求锁与超时保护，初始化/页签切换并行加载节点/任务/账号/设置；追更卡片 poster 固定左上角（`align-self:start`），操作按钮横跨卡片底部单行显示（`flex-wrap:nowrap; overflow-x:auto`）。
- 传输持续监控：`TriggerMode=interval` 且 `IntervalMinutes=0` 时使用 `runMonitorLoop`，每 10 秒执行轻量源目录扫描 `watchHasWork`（检查新文件、大小/时间变化，跳过 done 记录、已放弃指纹与失败冷却文件），只有存在待处理资源时才创建正式运行；空闲时不产生运行记录、日志和快照，扫描错误按 5 分钟节流提示。间隔大于 0 时仍按固定 ticker 触发。
- 目录加载稳定性（v0.9.5，借鉴 OpenList）：`cachedBrowseJSON` 缓存成功目录 30s、singleflight 合并并发请求（`refresh=1` 绕过缓存），后台加载使用脱离单客户端取消的独立超时上下文，缓存过期后上游临时失败返回上次成功目录；节点异常/限流等临时错误不缓存。分享目录读取在 stoken 相关失败时失效缓存并刷新 stoken 重试一次，确定性的链接过期/取消/不存在不重试；远程夸克/天翼目录代理增加 20s 缓存、节点路径解析结果直传 `fid`，前端进入已加载子目录直接带目录 ID 导航并记录面包屑 ID 映射，减少逐级 `ResolvePath/ResolveDir`。前端统一 `apiWithRetry` 对可重试目录错误自动重试 2 次（约 400ms/900ms），请求序号防旧响应覆盖新目录；分享根目录/子目录失败显示行内重试，子目录错误保持展开，夸克/天翼远程选择器显示重试按钮并设置 30s 超时；链接失效/目录不存在/未登录等确定性错误不重试。
- 追更任务表单：运行方式与传输任务一致（间隔/cron 分段 + 文本框，无 cron 预设下拉）；新建追更/传输任务 cron 默认值与所有 cron 输入示例统一为 `0 1,4,7,10,13,16,19,20,21,22,23 * * *`（`DEFAULT_CRON`，已保存任务不变）；`maxUpdateDays` 未填默认 10 天。
