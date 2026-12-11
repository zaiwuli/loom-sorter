# Loom Sorter

面向 NAS 本地目录与 115 网盘的独立媒体整理工具：**声明式规则驱动 · Dry-run 预览优先 · 全量 WAL 操作日志与可逆回滚**。

Loom Sorter 与专注解压的 [Loom v2](https://github.com/zaiwuli/Loom) 松耦合协作：
- **本地/CD2 独立运行**：本地目录与 CloudDrive2 来源无需 Loom 即可完成全流程整理。
- **115 经云锦托管**：115 连接、请求配额与风控熔断统一归 Loom 所有，Sorter 通过联动通道（`/api/v1/link/p115/*`）执行列目录、建目录、移动、改名、删除，不再单独保存 115 Cookie；使用 115 后端前需先与云锦完成联动配对。
- **产物交接**：通过 `loom.handoff/v1` 清单文件或只读 Handoff API 消费 Loom 解压产物，并自动联动 Loom 的 115 熔断状态与活跃离线目录锁。

## 核心能力

- **声明式规则引擎（`sorter.rules/v1`）**：显式 `guard > junk > quarantine > explicit > pattern > fallback` 层级、`priority`、`unless` 防劫持、版本化历史、实时试跑 `trace` 与零请求影响预估。
- **高保真媒体解析**：严格防借壳 5 格式日期提取 + 显式 `year_overrides`、`SeriesKey` 聚类、原子包保护（BDMV / VIDEO_TS / 纯图集 / 写真套包）、伴生字幕/`.nfo` 最长词干绑定、SHA1+Size 跨库/同批查重。
- **安全底线**：
  - 所有写操作必须经不可变 `Plan`（绑定 `content_hash`）审批；拒绝任何 `overwrite/replace`。
  - 破坏性操作按类别二次确认；常规整理零硬删除（`trash` 移入 `.sorter-trash/<run_id>/` 保留 30 天），永久清除须经独立 `purge` Plan 与确认短语。
  - WAL 追加写 JSONL 日志（`fsync`）、Canary 首波 ≤ 50 项失败即停、115 分波限速经云锦统一配额与冷却管理（见 Loom 的 `LOOM_P115_HOURLY_LIMIT`/`LOOM_P115_DAILY_LIMIT`）、崩溃恢复与选择性/整批回滚（含 `DRIFTED` 检测与依赖闭合）。
- **外部 AI / Git 协作 & 可选 OCR 侧车**：开放 `sorter.snapshot/v1`（三档脱敏 + gzip）、`sorter.plan-proposal/v1`、`RulePatch` 增量审阅合并、代理隔离 GitHub 同步，以及 `profiles: ["ocr"]` 按需启停的 RapidOCR 侧车。
- **平滑迁移**：支持一次性导入 Loom v2 升级时导出的 `legacy-organize-export` JSON 并输出逐条迁移报告。

## 快速开始

```bash
docker compose up -d
```

打开浏览器访问 `http://<NAS-IP>:5657`。

### 按需启用 OCR 侧车

```bash
docker compose --profile ocr up -d
```
