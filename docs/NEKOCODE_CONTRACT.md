# NekoDispatch 与 NekoCode 的集成契约

本文面向升级 NekoCode 或维护 NekoDispatch 的开发者。上游 stdio 协议版本为 `nekocode-headless/3`（规范见 NekoCode 的 `docs/developers/STREAM_JSON.md`）；磁盘录制另用 runtime 协议 `2.0`。

企微、管理后台、定时计划和外部工单/Webhook 共用 `Router.Submit`。NekoDispatch 通过本机子进程与共享文件系统接入 NekoCode，两者 Go 模块解耦。升级时需分别验证对话、会话恢复、模型/思考强度隔离、删除与历史重建。

## 1. 接口总表

| 能力面 | NekoDispatch 入口 | NekoCode 实现 |
| --- | --- | --- |
| 进程启动、恢复与工作目录 | [config.go](../internal/daemon/config.go)、[session.go](../session/session.go)、[router.go](../router/router.go)、[entrypoint.sh](../entrypoint.sh) | `cmd/headless/`、`cmd/tui/`、`adapter/headless/stdio.go` |
| 帧收发、状态与图文附件 | [session.go](../session/session.go)、[stats.go](../session/stats.go)、[images.go](../router/images.go) | `adapter/headless/{types,codec,server,events}.go` |
| 反向审批与提问 | [answerControl](../session/session.go)、[router.go](../router/router.go) | `adapter/headless/{interactions,background_interactions}.go` |
| 模型/思考强度目录与切换 | [session/models.go](../session/models.go)、[router/models.go](../router/models.go)、[cards/models.go](../cards/models.go) | `cmd/internal/offline/commands.go`、`adapter/headless/operations.go`、`internal/app/bot_model.go` |
| 上下文快照与运行观测 | [session.go](../session/session.go)、[observe.go](../session/observe.go)、[stats.go](../session/stats.go) | `adapter/headless/{discovery,management,events}.go` |
| 原生会话删除 | [cards.go](../router/cards.go)、[delete.go](../session/delete.go) | `adapter/headless/operations.go` |
| 离线目录与角色/A2A | [roles](../session/roles.go)、[a2a](../external/a2a_real_test.go) | `cmd/internal/offline/commands.go` |
| 磁盘快照与录制回放 | [snapshot_file.go](../session/snapshot_file.go)、[rebuild.go](../obs/rebuild.go)、[obs/server.go](../obs/server.go) | `bot/session/`、`runtime/internal/recording/` |

## 2. 进程与身份约定

- **二进制选择**：`-bin` > `runtime.binary` > `NEKOCODE_BIN` > `PATH`（优先 `nekocode-headless`，其次 `nekocode-tui`），均须支持 `--headless`。
- **启动参数**：新对话 `<bin> --headless --include-partial-messages --attachment-dir <dir>`；恢复 `<bin> --headless --resume <session_id> --new-if-missing --include-partial-messages --attachment-dir <dir>`（按需加 `--role <id>`）。
- **连接与回收**：UTF-8 NDJSON，上游单帧上限 8 MiB，宿主扫描上限 16 MiB。空闲默认 10 分钟回收（保留绑定）。每个 worker 在首条 `model.set` 或 `user` 前执行一次 `initialize`（校验 `nekocode-headless/3` 并读取 `version`/`cwd`/`model`/`methods`）；**不提前持久化**尚未落盘的 `initialize.session_id`。

| 标识 | 归属与用途 |
| --- | --- |
| 卡片 ID / 路由键 | 宿主生成；手动卡多对话共用卡片工作区、各有路由键（`dialog-<UUID>`）与独立绑定。 |
| `session_id` | 上游分配，保存在 `.wecom-sessions.json`；由顶层 `session_id` 建立绑定，`PinSession` 阻止跨 ID 串线。 |
| `id` / `input_id` | 宿主在入站 `user.id` 分配；上游在所有输入生命周期帧、流帧与 `result` 中统一回传 `input_id`。 |
| `run_id` | 上游运行 ID，用于 `observe.run` 与历史轮次键 `<session_id>/<run_id>`。 |
| `request_id` / `tool_use.id` | 控制请求顶层回显 `request_id`；工具按 `tool_use.id` ↔ `tool_result.tool_use_id` ↔ `observe.run` 的 `call_id` 关联。 |

## 3. 消息与控制协议（`nekocode-headless/3`）

入站用户消息与双向控制均采用扁平信封：

```jsonl
{"type":"user","id":"u1","content":"查看目录"}
{"type":"user","id":"u2","content":[{"type":"text","text":"解释图片"},{"type":"image","path":"images/example.jpg"}]}
{"type":"control_request","request_id":"m1","method":"model.set","params":{"model":"openai/main","reasoning_effort":"high"}}
{"type":"control_response","request_id":"m1","ok":true,"result":{"provider":"openai","model":"gpt-4o","reasoning_effort":"high"}}
```

- **附件约定**：会话附件统一存放在宿主数据目录 `<DataDir>/attachments/<route>/` 下，启动子进程时通过 `--attachment-dir` 挂载为只读工作区根，避免污染项目工作区；图片以该目录内的绝对路径（或兼容相对 cwd 路径）经 `image.path` 传递（每条最多 8 张、单张 ≤20 MiB）；面板普通文件存放在 `<attachment-dir>/attachments-*` 并在文本中给出绝对路径，下载经 `GET /api/turns/{turnID}/attachments/{index}`，删对话/删任务或历史清理时联动回收。`/file` 由宿主直接回传工作区文件，不走 headless。
- **出站流消费**：
  - `system/session_bound`：恢复后必须先核对 `session_id`（仅当 `replaced_session_id` 匹配原绑定且 `reason == "session_not_found"` 时接受新 ID）。
  - `system/init`：更新模型/思考强度与当前轮次；`source.kind == "task_completion"` 标识后台协调轮次。
  - `system/session_changed`：更新绑定（固定路由跨 ID 切换会断开连接）。
  - `system/error`：带 `input_id` 时解除对应队列与去重并通知调用方；`fatal: true` 记录连接错误（未绑定前报告 `ErrResumeFailed`）。
  - `delta` / `assistant`：仅消费 `kind == "text"`，按 `message_id` 追加/替换面板预览（空文本撤回）；主助手 `tool_use`（`subagent_id == ""`）清空当前预览，忽略 `thinking` 与 `subagent` 增量。
  - `tool_use` / `tool_result`：记录工具活动与错误状态。
  - `event`：消费 `phase_changed`（`payload.phase`）、`context_updated`（直接解码 `payload` 为 `ContextSnapshot`，要求 `budget > 0`）、`subagent_started`（`payload.profile`）。
  - `result`：以 `ok` 为权威终态（`!ok` 即错误轮次），读取 `stop_reason`、`result`、`error`、`duration_ms`、`step_count`、`usage`。正常回复在 `result` 到达时立即交付，不等待观测 RPC。

### 控制方法清单

| 方向 / 方法 | 参数 → 结果 | 宿主约束 |
| --- | --- | --- |
| → `initialize` | `protocol_version: "nekocode-headless/3"` → `protocol_version`, `version`, `cwd`, `session_id`, `model`, `methods` | 首条 `model.set`/`user` 前执行一次；版本不匹配或失败关闭连接。 |
| → `model.set` | `model?`（`""` 恢复默认）、`reasoning_effort?`（`""` 恢复目标模型默认、`"auto"` 显式自动）→ `provider`, `model`, `reasoning_effort?` | 仅空闲调用；切模型未指定强度时自动附 `reasoning_effort: ""`；确认后落盘 `cards.db/conversation_models`，进程重建后在首条输入前重放。不修改全局 `config.json`。 |
| → `interrupt` | 无参数 | 仅允许中断面板发起且已收到 `init` 的当前轮次；保留排队消息，终态以 `result` 为准。 |
| → `context.snapshot` | 无 → `context` | `methods` 宣告且空闲时每 15s 轮询。 |
| → `observe.run` | `run_id` → `run`, `tools` | `methods` 宣告时在 `result` 后查一次，500ms 超时降级为帧统计，每轮仅结算一次。 |
| → `session.delete` | `session_id` → `deleted` | 独立临时进程调用（超时 30s），须核对 `request_id`、`ok: true`、`result.deleted == 目标 ID` 且目录已消失。 |
| ← `approval` | `params.tool_name` → `{"behavior":"allow"|"deny"}` | 无名单时放行；外部工单按来源白名单精确匹配（空名单全拒）。 |
| ← `question` | `params.questions` → `{"rejected":true}` | 无人值守渠道直接拒答。 |

- **离线目录**：`model list --json`（超时 8s，面板缓存 15s）与 `role list --json` 独立于运行中进程。
- **用量与投影**：本轮用量取 `result.usage`（`turnInput`/`turnCached`/`turnNew`/`turnOutput`/`turnReasoning`/`turnTotal`/`contextTokens`）；`observe.run` 覆盖时长、工具/子代理计数与工具轨迹。

## 4. 磁盘布局、删除与离线回放

- `~/.nekocode/config.json`（NekoCode 所有）：只读查询，会话切模不改写内容。
- `~/.nekocode/sessions/<session_id>/{session.json,session.commit.json}`：宿主直检快照状态（`present` / `incomplete` / `missing` / `unavailable` / `invalid_id`）；缺失且空闲可重建，冲突/不可用/不完整拒绝覆盖绑定。
- 删除：先校验身份与忙碌状态并持久化删除标记，停 worker，逐一通过 `session.delete` 删除并核验目录消失，再清观测历史、映射与卡片（每任务至少保留一段对话）。
- `<session_id>/runs/<run_id>/events.jsonl`（单行上限 8 MiB）：回放消费 `run_started`、`input_accepted`、`assistant_message`、`metrics_updated`、`run_summary`、`tool_started`、`tool_completed`（含 `write`/`edit` 文件提取）、`run_done`/`run_aborted`/`run_failed`。按完整 `session_id` 归属，观测库保留 90 天。

## 5. 升级回归命令

```sh
go test -count=1 ./...
go -C ../NekoCode test -count=1 ./adapter/headless
node --test web/*.cjs
candidate_dir=$(mktemp -d)
go -C ../NekoCode build -o "$candidate_dir/nekocode-headless" ./cmd/headless
REAL_NEKOCODE_BIN="$candidate_dir/nekocode-headless" go test -count=1 -v \
  -run '^(TestRealHeadlessImageAndResume|TestRealConversationModelIsolation)$' ./session ./router
```

按影响面重点核对：帧与拒绝（[init_frame_test.go](../session/init_frame_test.go)、[rejection_test.go](../session/rejection_test.go)、[dashboard_reply_test.go](../session/dashboard_reply_test.go)）、真实图片与恢复（[real_resume_test.go](../session/real_resume_test.go)、[session_lifecycle_test.go](../router/session_lifecycle_test.go)）、模型与思考强度隔离（[router/models_test.go](../router/models_test.go)）、观测结算（[observe_test.go](../session/observe_test.go)）、卡片删除（[cards_test.go](../router/cards_test.go)）及离线回放（[rebuild_test.go](../obs/rebuild_test.go)）。
