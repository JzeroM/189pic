# 重命名模板语法

模板社区和追更任务重命名都使用同一套 `{标签}` 语法。标签为空时会自动清理相邻的 `.`、`_`、`-` 和空格。

媒体识别在解析文件名前会把全角字符归一化，并将 `·`（中点）、`・`（日文中点）、`•`（项目符号）统一视为 `.` 分隔符，因此点分隔与中点分隔的原文件名会得到相同的识别结果；音频识别同时兼容 `DDP5.1.Atmos` 与 `DDP5.1 Atmos`，输出 `{audio_tag}` 统一为 `DDP5.1.Atmos`。内置模板字段间及音频标签输出统一使用 `.`；自定义模板仍可使用 `-`、`_`、`·` 或空格等其他分隔符。

## 基本写法

```text
{title}
{season:02}
{season:02|01}
{if:year} ({year}){/if}
{if:original_name~[CAS]} [CAS]{/if}
```

- `{标签}`：输出标签值，缺失时为空。
- `{标签:格式}`：格式修饰。数字补零如 `:02`，字符串 `:upper` / `:lower`，日期 `:yyyyMMdd`，类型中文 `:zh`。
- `{标签:格式|默认值}`：为空时使用默认值，如 `{season:02|01}`。
- `{if:标签}...{/if}`：标签有值时输出。
- `{if:标签~文本}...{/if}`：标签值包含文本时输出。
- `{if:标签!~文本}...{/if}`：标签值不包含文本时输出。
- 支持嵌套条件，必须用 `{/if}` 闭合。
- `{{` / `}}` 输出字面花括号。
- 模板包含 `/` 时会创建对应目录并作为相对路径保存在目标根目录下（内置模板均不含 `/`，手工模板可用）。
- 模板未使用扩展名标签时，自动补原文件扩展名。

## 常用标签

### 标题与 TMDB

| 标签 | 含义 | 示例 |
| --- | --- | --- |
| `{title}` | 标题：TMDB 标题 ＞ 任务名 ＞ 识别标题 | `怪奇物语` |
| `{original_title}` | 原名 | `Stranger Things` |
| `{task}` | 任务名称 | `怪奇物语追更` |
| `{original_name}` | 原文件名（含扩展名） | `怪奇物语.S01E08.mkv` |
| `{tmdbid}` / `{tmdb_id}` | TMDB ID | `66732` |
| `{media_type}` | 媒体类型 | `tv` |
| `{media_type:zh}` | 媒体类型中文 | `剧集` |

### 季、集、日期

| 标签 | 含义 | 示例 |
| --- | --- | --- |
| `{season}` / `{season:02}` | 季号 | `1` / `01` |
| `{episode}` / `{episode:02}` | 集号 | `8` / `08` |
| `{episode_end}` / `{episode_end:02}` | 多集结束集（单集为空） | `9` / `09` |
| `{season_episode}` | 季集组合（自动拼接范围） | 单集 `S01E08` / 多集 `S01E08-E09` |
| `{date}` / `{date:yyyyMMdd}` | 日期 | `2024-01-05` / `20240105` |
| `{part}` / `{part:02}` | 分卷/部数 | `2` / `02` |
| `{year}` | 年份 | `2024` |

### 画质、片源、编码

| 标签 | 含义 | 示例 |
| --- | --- | --- |
| `{resolution}` / `{video_format}` | 分辨率 | `2160p`、`1080p` |
| `{quality}` | 兼容别名，同分辨率 | `1080p` |
| `{source}` | 片源 | `WEB-DL`、`BluRay`、`HDTV` |
| `{platform}` | 流媒体平台 | `HMAX`、`NF`、`DSNP`、`AMZN`、`ATVP`、`iQIYI` |
| `{hdr}` | 动态范围 | `HDR10+`、`DV`、`SDR` |
| `{bit_depth}` | 位深 | `10bit`、`8bit` |
| `{video_codec}` / `{codec}` | 视频编码 | `x265`、`HEVC`、`H.264` |
| `{video_codec:upper}` | 视频编码转大写 | `X265` |

### 音频、版本、发布组

| 标签 | 含义 | 示例 |
| --- | --- | --- |
| `{audio_codec}` / `{audio}` | 主音频编码 | `DDP`、`DTS-HD MA`、`AAC` |
| `{audio_channels}` | 声道 | `7.1`、`5.1`、`2.0` |
| `{audio_tag}` / `{audioTag}` | 组合音频（编码+声道+Atmos） | `DDP5.1`、`DDP5.1.Atmos`、`DTS-HD MA 7.1` |
| `{edition}` | 版本 | `EXTENDED`、`UNRATED`、`IMAX` |
| `{customization}` | 修正标记 | `PROPER`、`REPACK`、`REMASTERED` |
| `{release_group}` | 发布组 | 方括号组或 `-GROUP` |

### 文件与序号

| 标签 | 含义 | 示例 |
| --- | --- | --- |
| `{file_ext}` / `{fileExt}` | 带点扩展名 | `.mkv` |
| `{ext}` | 不带点扩展名 | `mkv` |
| `{name}` | 原文件名主体 | `怪奇物语.S01E08.1080p` |
| `{orig}` | 原完整文件名 | `怪奇物语.S01E08.1080p.mkv` |
| `{seq}` / `{seq:02}` | 递增序号 | `7` / `07` |

## 集数范围用法

自定义模板可以使用集数范围：

| 标签 | 单集文件 | 多集文件（第 1-2 集） |
| --- | --- | --- |
| `{episode}` | `1` | `1` |
| `{episode_end}` | 空 | `2` |
| `{episode_end:02}` | 空 | `02` |
| `{season_episode}` | `S01E01` | `S01E01-E02` |

示例模板：

```text
{title} - S{season:02}E{episode:02}{if:episode_end}-E{episode_end:02}{/if}{file_ext}
```

- 单集 `Show.S01E01.1080p.mkv` → `Show - S01E01.mkv`
- 多集 `Show.S01E01-02.1080p.mkv` → `Show - S01E01-E02.mkv`
- 也可以直接使用 `{season_episode}`：
  ```text
  {title} - {season_episode}{file_ext}
  ```
  单集输出 `S01E01`，多集输出 `S01E01-E02`。

支持识别的范围写法包括：

- `S01E01-E02`
- `S01E01-02`
- `S01E01~E02`
- `S01E01E02`
- `E01-E02`
- 裸数字 `08-09` / `08~09`

说明：

- 单集文件 `{episode_end}` 为空，`{if:episode_end}` 条件不输出。
- `{season_episode}` 会自动在 `episode_end > episode` 时追加 `-E02` 形式。
- `2160p`、`1080p`、`10bit`、年份等不会误识别为集数范围。
- 内置模板统一只输出首集 `S{season:02}E{episode:02}`，不使用集数范围标签；复制为自定义模板后可自行加入范围写法。

## 包含 / 不包含条件用法

- `{if:标签~文本}...{/if}`：标签值包含指定文本时输出。
- `{if:标签!~文本}...{/if}`：标签值不包含指定文本时输出。
- 条件块必须用 `{/if}` 闭合，支持嵌套。
- 文本匹配为普通字符串包含判断，区分大小写。
- 可使用任意标签，如 `{original_name}`、`{title}`、`{video_codec}`。

示例：

```text
{title}{if:original_name~[CAS]} [CAS]{/if}{file_ext}
```

- `Movie [CAS].mkv` → `Movie [CAS].mkv`
- `Movie.mkv` → `Movie.mkv`

```text
{title}{if:original_name!~[CAS]} (无CAS){/if}{file_ext}
```

- `Movie.mkv` → `Movie (无CAS).mkv`
- `Movie [CAS].mkv` → `Movie.mkv`

说明：

- `{original_name}` 是完整原文件名（含扩展名）。
- 条件只控制输出内容，不改变识别结果。
- 内置模板不使用包含 / 不包含 CAS 条件；自定义模板仍可正常使用。

## 示例

### 手动目录模板示例：电影

```text
{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/{title}{if:year} ({year}){/if}{if:resolution}.{resolution}{/if}{if:video_codec}.{video_codec:upper}{/if}{if:audio_codec}.{audio_codec}{/if}{if:release_group}.{release_group}{/if}{if:original_name~[CAS]} [CAS]{/if}{file_ext}
```

输出：

```text
沙丘 (2021) {tmdb=438631}/沙丘 (2021).2160p.X265.DTS-HD MA.GROUP.mkv
```

### 手动目录模板示例：剧集

```text
{title}{if:year} ({year}){/if}{if:tmdbid} {tmdb={tmdbid}}{/if}/Season {season:02}/{title} - {season_episode}{if:resolution}.{resolution}{/if}{if:video_codec}.{video_codec:upper}{/if}{if:audio_codec}.{audio_codec}{/if}{if:release_group}.{release_group}{/if}{if:original_name~[CAS]} [CAS]{/if}{file_ext}
```

输出：

```text
怪奇物语 (2016) {tmdb=66732}/Season 01/怪奇物语 - S01E08.1080p.X265.DTS-HD MA.mkv
```

## 正则匹配

- 「匹配正则」只匹配原文件名主体（不含扩展名），留空表示应用于全部文件。
- 正则不匹配时保持原文件名。
- 填写正则后支持 `$1`、`$2` 捕获组，模板输出作为正则替换内容。
