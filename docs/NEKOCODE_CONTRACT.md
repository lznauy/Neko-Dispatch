# NekoDispatch 与 NekoCode 的集成契约

本文供升级 NekoCode、维护 NekoDispatch 的开发者使用。基线为 2026-11-24 核对的两个工作树，NekoDispatch 的 HEAD 为 `ba34dfe`，NekoCode 的 HEAD 为 `1f58590`，均含未提交改动。上游 stdio 协议版本为 `nekocode-headless/2`；磁盘录制事件另用 runtime 协议版本，本次为 `2.0`。提交号用于定位，具体能力以部署的二进制及其应答为准。

企业微信、管理后台、定时计划和外部事件（工单或 Webhook）共用 `Router.Submit`。NekoDispatch 通过本机子进程和共享文件系统接入 NekoCode。两者可以独立构建，NekoDispatch 的 Go 模块不依赖 NekoCode。面板 HTTP、工单 HTTP 和企微 WebSocket 都终止在 NekoDispatch。NekoCode 自带的企微连接器、runtime HTTP 和 ACP 均未用于这条集成链路。升级时即使聊天仍能收到回复，也要分别验证会话恢复、模型隔离和历史重建。

### 2026-11-29 角色与 A2A 增补

宿主以 `role list --json` 查询 NekoCode 角色目录。包的来源、可用入口和扫描错误由 NekoCode 提供。可启动的包使用完整 ID 传给 `--role`。

入站 HTTP+JSON 由 Dispatch 处理。Agent Card 公布配置中的接口地址，`messageId` 对应幂等事件，`contextId` 对应来源内的对话，Task ID 对应持久化执行 ID。出站派单通过 NekoCode 默认角色的原生工具完成。[配置与调用示例](../README.md#通过-a2a-派单) 和 [真实双端联调用例](../external/a2a_real_test.go) 覆盖这条链路。

## 1. 接口总表

下表右栏均为 **NekoCode 仓库根目录**下的路径。左栏链接直接打开本仓库的消费代码。上游协议说明见 NekoCode 的 `docs/developers/STREAM_JSON.md` 和 `headless/README.md`。

| 接口与影响范围 | NekoDispatch 消费入口 | NekoCode 实现 |
| --- | --- | --- |
| CLI 选择、工作目录、进程启动和恢复；所有对话 | [配置](../internal/daemon/config.go)、[进程与帧](../session/session.go)、[路由](../router/router.go)、[容器入口](../entrypoint.sh) | `cmd/headless/`、`cmd/tui/`、`headless/stdio.go`、`runtime/standard/standard.go` |
| stdin 用户输入、stdout 生命周期、结果与错误；消息投递与关联 | [提交和投递](../router/router.go)、[协议解码](../session/session.go)、[轮次状态](../session/stats.go) | `headless/{types,codec,server,events}.go` |
| 工作区图片文件与图文块；图片理解及恢复后引用 | [图片准备](../router/images.go)、[发送](../session/session.go)、[容器卷](../docker-compose.yml) | `headless/{types,server}.go`、`docs/users/IMAGES.md` |
| 上游主动请求工具审批、结构化提问；工具执行与交互完成 | [answerControl](../session/session.go)、[来源策略](../router/router.go) | `headless/{interactions,background_interactions,events}.go` |
| 模型目录、默认模型、会话级切换 | [模型协议](../session/models.go)、[切换与缓存](../router/models.go)、[偏好存储](../cards/models.go) | `cmd/internal/offline/commands.go`、`headless/management.go`、`runtime/standard/adapter.go`、`bot/core/bot_services.go` |
| 上下文快照、运行投影；两个只读控制方法 | [快照拉取](../session/session.go)、[运行结算](../session/observe.go)、[字段](../session/stats.go) | `headless/{discovery,management,events}.go`、`runtime/{observe,protocol}.go` |
| 卡片下各对话的原生会话删除；一个写控制方法 | [删除协调](../router/cards.go)、[独立删除连接](../session/delete.go) | `headless/management.go`、`bot/core/bot_session.go` |
| 快照文件存在性、运行日志回放、正文读取；跨进程磁盘依赖 | [快照判定](../session/snapshot_file.go)、[同步入口](../internal/daemon/run.go)、[重建](../obs/rebuild.go)、[详情读取](../obs/server.go) | `bot/session/{snapshot,commit}.go`、`runtime/internal/recording/recording.go`、`runtime/internal/core/protocol.go` |

## 2. 进程、身份及会话归属

| 项目 | 双方约定 |
| --- | --- |
| 可执行文件 | 显式 `-bin`、配置 `runtime.binary`、环境变量 `NEKOCODE_BIN` 按此顺序生效。自动查找优先 `nekocode-headless`，其次 `nekocode-tui`。两种入口都须接受 `--headless`。Docker 入口在缺二进制时可从挂载的 `/opt/NekoCode/cmd/headless` 或 `cmd/tui` 构建。该构建只在指定命令缺失且属于脚本支持的名称时发生。配置文件中的相对路径按配置目录展开，裸命令查 PATH。 |
| 对话进程 | 首次使用启动 `<bin> --headless --include-partial-messages`；已有绑定启动 `<bin> --headless --resume <session_id> --new-if-missing --include-partial-messages`。恢复通过 CLI 参数完成，宿主没有调用 `session.resume` 或 `session.history`。进程继承环境，`cwd` 取卡片工作区；显式绑定的任务直接使用已登记的项目根目录；未绑定的企微和手动卡优先用共享工作区，其次用工作区父目录下的卡片子目录，未配置时新任务使用 `<数据目录>/workspaces/<任务标识>/`，旧任务保留升级时的工作目录；未绑定项目的外部工单和 Webhook 使用来源工作区下的卡片子目录，手动卡的多个对话共享卡片工作区、各有会话。 |
| 标准流 | stdin/stdout 均为 UTF-8 NDJSON，每行一个完整 JSON 对象。stdout 专供协议，诊断走 stderr。上游帧大小限制为 8 MiB，宿主 stdout 扫描上限为 16 MiB；宿主写入前没有对应的帧长预检。上游 stdin 遇空行、无效 JSON 或缺少 type 会报连接错误。宿主读取 stdout 时空行跳过，单行 JSON 或已知字段类型解码失败会丢掉整帧并记录解码错误，扫描失败或 EOF 会终止该连接。 |
| 生命周期 | 宿主按需复用/回收工作进程，默认每分钟检查一次，空闲满 10 分钟可回收，负的 `runtime.idle_timeout` 禁用回收。回收保留绑定。关闭通过 Go context 取消，替代 worker 启动前等待旧代收尾。模型目录通过一次离线查询读取。删除通过独立 headless 连接完成，并校验删除应答。 |
| 能力发现 | 普通聊天按轮次的 `system/init.capabilities` 启用观测。角色和模型目录独立于运行时。 |

### 哪个 ID 对应什么

| 标识 | 产生方和生命周期 | 使用位置 |
| --- | --- | --- |
| 卡片 ID、对话路由键 | 宿主产生。每张卡有初始对话，路由键等于卡片键；后台手动卡可另建 `dialog-<UUID>` 对话。企微新路由按机器人和聊天目标隔离，已有部署可沿用旧键。 | 卡片 ID 校验正在操作的对象；对话路由键定位 worker、绑定和模型偏好。创建卡片/对话本身即可完成，无需已有 NekoCode session。 |
| `session_id` | 上游分配，一个持久对话可跨多个进程。宿主按协议帧顶层 `session_id`、再按 `server.session_id` 取值。 | 宿主在数据目录的 `.wecom-sessions.json` 保存「对话路由键 → 当前 session_id」。通用读循环先取会话 ID，再分派帧；即使是没有业务处理分支的 input_queued 也可能建立绑定。只允许当前代 worker 写回。路由固定绑定，已绑定后收到另一 ID 会关闭连接，防止对话串线。 |
| `uuid` / `user_message_uuid` | 宿主给每条输入分配或传递 UUID；上游以 `user_message_uuid` 回传。输出帧自己的 `uuid` 是帧 ID。 | 区分同一会话内并发提交的输入及回复目的地。输入缺 ID 时宿主生成 UUID。企微按机器人作用域处理消息 ID，非旧路由的非空消息 ID 先派生为 UUID。路由去重缓存为进程内 10 分钟、最多 4096 项，会话另有连接内去重。重启后不能以此保证仅执行一次。 |
| `run_id` | 上游运行 ID，一次运行一个，可能来自后台任务。 | `observe.run` 查它；实时和离线轮次在两个 ID 齐全时共用 `<session_id>/<run_id>` 作历史键。不可只取数字序号，不同 session 或进程可有相同序号。 |
| `request_id`；工具调用 ID | 控制请求由发起方生成，响应原样回显。工具调用由上游生成。 | 控制应答只解挂对应请求。工具用 `tool_use.id`、`tool_result.tool_use_id` 配对，再尝试与 `observe.run` 的 `tools[].call_id` 关联。不同子代理或重复调用复用原始 ID 时，上游会为冲突的 wire ID 另发 UUID；两个非空 ID 不同，宿主不会按名称强行合并，轨迹可能多一行。 |

例如，一张手动卡的初始路由和第二个对话可以分别绑定 S1、S2，各自多轮共用自己的 session。重启后仍按这两条绑定恢复。删除卡片会逐一处理两个对话当时绑定的 S1、S2；此前已经脱离绑定的历史 session 不会按时间或工作区猜测归属。绑定和卡片登记的实现见[会话映射](../router/session_map.go)与[对话注册](../cards/cards.go)。

## 3. 消息协议

以下各行是独立帧；示例 ID 已简化。输入、结果与控制请求分别使用不同的 ID 空间。

```jsonl
{"type":"user","uuid":"u1","message":{"role":"user","content":"查看目录"}}
{"type":"user","uuid":"u2","message":{"role":"user","content":[{"type":"text","text":"解释图片"},{"type":"image","path":"images/example.jpg"}]}}
```

纯文本用字符串，图文用有序块数组，纯图片可以省略文本块。企微由宿主先下载、解密并保存到工作区的 `images/`，再传相对于该 worker 的 cwd 的本地文件路径。管理面板允许选图和普通文件，工单入口提交文本。面板有附件时用 `multipart/form-data` 提交 `cardId`、`text` 和重复的 `files`，最多 8 件、每件 20 MiB、合计 32 MiB。宿主按内容识别 PNG、JPEG、GIF、WebP 并构造图片块；其他文件在用户文本中列出工作区相对路径，由 Agent 的工具读取。附件存放在接收该轮的 worker 工作区内独立的 `attachments-*` 目录中，可供后续轮次引用。企微图文上限为每条 8 张（含引用）、每张明文 20 MiB。NekoCode 校验路径仍在工作区内，按块顺序生成 `[Image #N]` 引用，并尝试保存会话附件。部分读图或保存错误会上交原路径继续处理；宿主与子进程需要能看到同一源文件，历史图片也取决于引用路径仍可读。`/file` 由宿主直接从工作区回传文件，不产生 headless 轮次。

面板为新上传的文件记录可移植的下载名、原文件位置和 SHA-256。发送结果和轮次详情的 `attachments` 是按上传顺序排列的文件名。浏览器通过 `GET /api/turns/{turnID}/attachments/{index}`（索引从 0 开始，轮次 ID 作一个 URL 段编码）下载原始字节。文件名通过 HTTP Content-Disposition 传递；原文件被移走或修改时，下载接口返回错误。旧轮次仍展示当时的附件引用。


| 上游输出 | 宿主读取的字段和对行为的影响 |
| --- | --- |
| `system/init` | 正常前台轮次开始时报告会话、`run_id`、`model`、`cwd`、`nekocode_version`、顶层 `capabilities: string[]`。模型优先取顶层字符串，其次取 `server.model` 的字符串或对象的 `model`。后台审阅由 `nekocode_source.kind == "task_completion"` 且带 run ID 识别，暂时挂起队首的前台输入，并以该后台 run ID 作为审阅轮次的输入关联 ID。普通 worker 无需等待第一条 init 才能写入用户输入。 |
| `system/session_changed` | 宿主处理顶层 `session_id` 更新；固定路由的身份检查先于事件处理，所以跨 ID 切换会触发关闭。 |
| `assistant`、`user` | `message.content[]` 中 `text.text` 是助手文本；`tool_use.{id,name,input}` 开始一条工具活动，`tool_result.{tool_use_id,is_error}` 结束对应活动。企微只投递最终非空回复，不逐块重复发送。 |
| `system/nekocode_event` | 当前消费三个 `event_type`。 `phase_changed` 读 `payload.phase`；`context_updated` 读 `payload.context`，要求 `budget > 0`；`subagent_started` 读 `payload.profile`，兼容旧 `payload.type`。其他事件没有对应宿主动作。 |
| `result` | 终态。用 `user_message_uuid` 定位投递，用 `run_id` 定位观测；`result` 为文本，`is_error` 为布尔值，另读 `errors[]` 首项、`stop_reason`、`duration_ms`、`step_count`、可选 `nekocode_usage`。失败且正文为空时提供通用提示。缺关联字段时本地可按当前 FIFO 轮次补值，新的乱序或后台语义不能依赖此补值。 |
| `system/error` | 对入队拒绝，`rejected_uuid` 指定被拒的输入，`error` 给出原因；当前上游在接收层直接拒绝时不发 result。宿主解除对应队列和去重记录，并通知原调用者。这只清除 session 级去重，企微路由层短期缓存仍可过滤平台重投。`fatal:true` 记录连接错误；带 `--resume` 且尚未绑定时收到 fatal 会报告恢复失败。 |
| `system/session_bound` | 恢复后先核对 `session_id`。只有 `replaced_session_id` 匹配原绑定且 `reason` 为 `session_not_found` 才接受新 ID。确认前不发送首条用户输入。格式、数据或存储错误由 `error_code` 标识，保留绑定。 |
| 管理面板回复预览 | 对话进程使用 `--include-partial-messages`。按 `user_message_uuid` 关联发起请求。只消费 `stream_event.event.type=content_block_delta` 中 `delta.type=text_delta` 的 `delta.text`，按顶层 `message_id` 追加。后续 `assistant.message.content[].type=text` 按 `message.id` 替换同块，空文本撤回。主助手发起工具调用时清空当前预览，同一调用消息内的文字也不进入回复。子代理调用不会清空主助手预览。忽略 thinking 与 subagent 的增量。最终以 `result` 替换整个预览。 |
| 面板 HTTP | `POST /api/sessions/{chatID}/messages` 默认返回 JSON。使用 `Accept: application/x-ndjson` 时，卡片接口返回按行分隔的 UTF-8 JSON。零或多条 `preview` 含 `edits[]`（`id,text,replace?`），最后一条为 `result` 或 `error`。首帧前的请求错误仍走 HTTP 错误码。浏览器断连后，已接收的轮次继续结算。 |
| 其他帧 | `system/input_queued`（`accepted_uuid`）、`system/input_accepted`、`system/input_duplicate`、`control_cancel_request` 等没有宿主处理分支。当前提交按 FIFO，以 result 或可关联的拒绝结束等待；若上游改为只发新的终态，调用方可能一直等到请求超时或连接关闭。 |

**提交成功的含义取决于入口。** 企微在写入 stdin 后返回，企微目标稍后收到最终回复。管理后台先注册 UUID 收件方，再等待 result 或带该 UUID 的拒绝；浏览器断开只结束该请求的等待，迟来的回复仍归原收件方。外部工单 HTTP 将事件持久入队，新执行返回 202；后台 worker 用 execution ID 作输入 UUID，把结果和轮次 ID 存回执行记录。守护进程重启将遗留的 running 标为 interrupted；补发回调只重试通知。参见[工单受理](../external/http.go)、[任务执行](../external/service.go)、[恢复与去重](../cards/executions.go)。

**受理与失败的顺序。** stdin 写成功只说明管道接收了字节。上游先发 `input_queued`，再选择运行。图片路径校验不通过时可直接收到错误 result、没有 init；`StartRun` 本身报错时可收到没有 run ID 的 init 和错误 result。这两种结果仍用输入 UUID 投递。正常回复在 result 时交付，不等待观测 RPC。

| 当前上游限制或特殊帧 | 对宿主的影响 |
| --- | --- |
| 输入要求 | 宿主发送的根用户消息 role 为 `user`，省略 priority 即 FIFO。上游拒绝空白纯文本、非 null 的 `parent_tool_use_id`、`shouldQuery:false` 及除空串、`next` 以外的 priority。 |
| 队列和 ID | 上游接收队列最多 32 项、合计 16 MiB，按文本、ID、图片路径和标签计量。队满时错误帧带 `rejected_uuid`。单个 ID 最长 256 字节，超长错误不带该关联字段，宿主无法据此结束对应等待。每连接已受理 10000 个不同输入后，再受理新 ID 会触发连接错误。 |
| 进程退出 | 上游输出队列满、积压超过 16 MiB 或写出超限帧均可能报错。宿主遇 EOF 或扫描失败会收尾；等待结果的调用方若还没收到结果，会获得进程退出错误。下一代进程不会自动重放结果未知的输入。 |
| `system/message` | 当前上游以字符串 `message` 发送系统提示，宿主统一帧结构期待对象，因此会记录解码错误并跳过提示。它不能作为聊天终态或唯一的错误通知。 |

字段定义见[帧解码与投递](../session/session.go)、[结果关联](../session/observe.go)与[队列状态](../session/stats.go)。

## 4. 双向控制方法

请求把方法放在 `request.subtype`；成功正文在 `response.response`，失败原因为 `response.error`。响应的标准关联 ID 在内层 `response.request_id`。常驻连接优先取顶层 `request_id`，没有时才取内层；两处同时出现应保持一致。独立删除连接只接受标准内层 ID。

```jsonl
{"type":"control_request","request_id":"m1","request":{"subtype":"model.set","model":"openai/main"}}
{"type":"control_response","response":{"subtype":"success","request_id":"m1","response":{"provider":"openai","model":"gpt-4o"}}}
{"type":"control_response","response":{"subtype":"error","request_id":"m2","error":"unsupported method"}}
```

### NekoDispatch 发起的控制请求

模型目录通过离线命令 `model list --json` 读取可选配置和默认配置名，查询超时 8 秒，面板缓存 15 秒。

下表参数均位于 `request` 内，成功字段均相对于 `response.response`。

| 方法 | 参数 → 成功字段 | 调用条件、确认与降级 |
| --- | --- | --- |
| `interrupt` | 仅发 subtype，保留排队消息 | 面板仅允许中断由面板发起且已收到 init 的当前轮次。发送前校验消息 UUID 和 run_id。控制应答只确认请求，最终状态以 result 为准。 |
| `model.set` | `model` 传配置名 → `model: string` | 在目标对话的空闲进程切换，首轮前也可调用。指定非空配置键时直接发请求；恢复默认时才重新探测目录。等待匹配 ID、success 和非空模型应答。回显可为底层模型标识，不要求等于配置名。确认后才存本地 `cards.db/conversation_models`（route、card_id、model）；进程重建时在第一条用户输入前重放。恢复默认时应用新探测到的 active 并清除本地偏好。明确拒绝返回错误；确认状态不明或本地保存失败则关闭该代进程。若保存的配置键失效，重放失败时本条输入不会发出。上游必须维持 `SwitchSessionModel → SwitchModelRuntime` 的会话级语义，面板操作不能改写 NekoCode 全局配置，也不能回退到写全局默认值的命令。 |
| `context.snapshot` | 无 → `context: object` | 每 15 秒检查一次，仅在已宣告能力且会话空闲时拉取；运行中也可从推送的 `context_updated` 更新。两条路径要求 `context.budget > 0`。失败或应答过期略过。 |
| `observe.run` | `run_id` → `run: object, tools: array` | 有能力且轮次有 run ID 时，在 result 后查询一次。500 毫秒内合并运行时长、计数、错误与工具轨迹；无能力、失败、断连、超时则按 result/帧统计结算。每轮只结算一次，迟到响应丢弃。当前实现对成功但尚在更新的投影不再重试。上下文与运行观测共享最多 16 个待匹配请求标记；模型 RPC 独立匹配。 |
| `session.delete` | `session_id` → `deleted: string` | 从卡片工作区另起未恢复目标的进程，超时 30 秒。上游要求空闲、目标非当前会话。宿主直接调用（无能力预检），以内层 ID、success 和 `deleted == 目标 ID` 确认，再检查目标目录已消失。只退出 0 或没有匹配 ACK 均不能作为成功。 |

**上游发起的两个请求**使用相同的信封，宿主把收到的 ID 原样写进应答。后台子代理也可能在前台 result 之后发起请求；上游核实其 session 归属，可附 `nekocode_subagent_id`、`nekocode_run_id`，宿主沿用该来源的策略。

| 方法 | 上游请求 | 宿主成功应答的正文及边界 |
| --- | --- | --- |
| `can_use_tool` | 按 `request.tool_name` 决策；上游还可携带 input、tool_use_id、子代理信息。 | `{"behavior":"allow"}` 或 `{"behavior":"deny"}`。无工具名单时同意当次请求；外部工单按来源名单精确匹配，空名单拒绝全部。这里处理的是上游实际发出的审批请求。 |
| `nekocode_question` | `request.questions` 描述提问。 | `{"rejected":true}`。无人值守渠道直接拒答。当前宿主不为未知请求子类型回复；若新版本引入必须应答的交互，应在接入时明确实现，否则该轮可能停在等待状态。 |

### 指标字段与数据来源

- **本轮用量**取 `result.nekocode_usage`。消费字段为 `turnInput`、`turnCached`、`turnNew`、`turnOutput`、`turnReasoning`、`turnTotal`、`turnCacheReported`、`contextTokens`。宿主累计总量按输入加输出计算，缓存和推理属于细分项，当前上下文占用另计。查询历史库时会重算 `turnTotal = turnInput + turnOutput`、`turnCacheReported = turnCached + turnNew > 0`。缺 metrics 时可以正常回复，但用量可能显示零。
- **上下文**由 `context.snapshot` 或 `context_updated` 提供，相同的 camelCase 结构。包括 `budget/used/free/percentUsed`、`segments[]`（key、label、tokens、tone、percent）、系统与消息构成、压缩、缓存与子代理统计。宿主按 `tokens / budget × 100` 重算各段百分比。精确 JSON 标签集中在 [ContextSnapshot](../session/stats.go)。
- **运行投影**读取 `run.{id,started_at,finished_at,duration_ms,tools,tool_errors,subagents,error}` 与 `tools[].{call_id,name,status,is_error,started_at,finished_at,duration_ms}`。时间字段为可用 Go `time.Time` 解码的 RFC 3339 字符串，毫秒时长为整数。工具按调用 ID 合并时长与帧侧的参数摘要；对旧数据缺 ID 的情形才尝试名称/位置。当前上游的运行摘要不含原始 `error`，错误详情优先看 result。相同工具名称可以在一轮中出现多次。

## 5. 文件系统与删除边界

| 数据及所有者 | 宿主操作和兼容条件 |
| --- | --- |
| `~/.nekocode/config.json`，NekoCode 所有 | 宿主经离线 CLI 读取模型目录及配置默认值。本次上游无配置文件时的内置默认键为 `deepseek/default`，模型为 `deepseek-v4-flash`（`bot/config/config.go`）；部署默认值以`model list --json` 的 `active` 为准。服务以哪个用户、HOME 和二进制运行，会影响模型及会话可见性。会话切模保持全局配置**内容**字节一致；上游 `config.Load` 读取已有文件时会尝试把权限收紧为 `0600`。 |
| `~/.nekocode/sessions/<session_id>/session.json` 及同目录 `session.commit.json`，NekoCode 所有 | NekoDispatch 直接检查普通文件可读性，不解析快照内容。空 ID 或根路径为空且 ID 合法时返回空状态（未检查）。主文件可读为 present；仅剩 commit 标记为 incomplete；会话目录或其内两文件缺失、且 sessions 根目录可访问时为 missing；根目录或文件访问异常为 unavailable；含路径分隔符等非法 ID 为 invalid_id。文件观测用于在线进程复用和面板状态。启动恢复时由 NekoCode 判定是否可恢复。 |
| `<session_id>/runs/<run_id>/events.jsonl`，NekoCode 所有，位于上述 sessions 根下 | 守护进程启动时回放有绑定的会话，轮次详情另外按需读取；一行一个事件。布局、事件名或正文编码改变时，即使 headless 对话正常，也可能缺历史或正文。 |
| 工作区 `images/`、NekoCode 历史附件 | 前者由宿主写入，是解密后的源图片；历史附件随 NekoCode 会话维护。当前 Compose 分别挂载工作区、sessions 和 `~/.nekocode/tmp/images`。会话附件目录为 `tmp/images/<session_id>/`；检查点由上游另存于 `~/.nekocode/checkpoints`。示例 Compose 没有显式挂载检查点或 NekoCode 全局配置文件。删除 NekoCode session 不等于清理宿主工作区。 |
| `.wecom-sessions.json`、`cards.db`、观测库 `obs.db`，NekoDispatch 所有 | 映射保存当前绑定，卡片库保存路由/对话/偏好/删除标记，观测库保存可查询的轮次索引。映射不可读时拒绝覆盖。重开路由优先查映射，有卡片和观测存储时可回查最后的 session。 |

**恢复。** 对已有绑定，存储不可用或 ID 不合法时拒绝新开；快照不完整时拒绝冷恢复，存活的原进程仍可继续并有机会修复。确认快照缺失时，空闲进程可被替换并在下次输入创建新 session；正在运行时不强行换绑。上游恢复报错时保留仍存在的绑定。同一个 session ID 被多条路由占用时，冷启动拒绝恢复。离线回放遇到映射归属冲突时跳过该会话，同一秒的旧格式录制也会跳过。

**删除。** 删除协调器核对卡片 ID、请求所见 session、各对话当前绑定和活动 worker，映射缺失时可回查该路由的观测库绑定；有提交、忙碌、身份冲突或其他路由共用目标时拒绝。先持久化目标集合，阻止新输入，停 worker 并刷新观测写入。每个非空目标经原生删除、确认目录消失后才清理对应路由历史，最后清除映射和卡片登记。上游负责快照、会话内运行记录、会话附件和检查点。部分失败保留标记与目标，重试沿用相同目标。即使目标目录已消失，宿主仍发原生删除并要求成功 ACK；上游需要对已不存在的合法目标幂等确认。宿主独立验证的是 session 目录消失，附件与检查点的清理由原生方法负责。

管理后台单独删除对话时沿用同一个 `session.delete` 契约，以选中对话当前绑定的 session ID 为目标。每个任务至少保留一段可用对话，仅剩一段时界面禁用删除，服务端拒绝过期页面的删除请求。删除标记按对话持久化，失败后重试使用原目标。其余对话各自的绑定和轮次继续保留。对话改名仅更新 NekoDispatch 的登记名称。


### 离线回放的事件字典

历史重建和对话详情只读取常规录制文件。读取事件时按 `session_id` 和 `run_id` 核对归属，兼容缺省标识的旧记录。旧版时间戳批次目录按同一 UTC 秒匹配会话。事件通过 `type`、`time` 和 `payload` 解码。两处扫描上限均为单行 8 MiB，超长行之后的终态或正文可能无法读取。

| events.jsonl 中的 type | 读取的 payload 与索引行为 |
| --- | --- |
| `run_started` | 尝试取可选 `model`。当前上游运行起始事件可以没有 payload，单靠回放不能保证恢复模型名。 |
| `input_accepted`、`assistant_message` | `content: string`；详情取首条非空输入和最后一条助手正文。记录被裁剪或缺文件时可有统计但无正文。 |
| `metrics_updated` | 取最后一份的 `turnInput/turnCached/turnNew/turnOutput/turnReasoning/contextTokens`。快照为采样值，同一轮内不逐事件累加。 |
| `run_summary` | `step_count`、`stop_reason`；缺原因时按最终是否出错补 success/error。 |
| `tool_started`、`tool_completed` | 从 started 取 `tool_name/call_id/args`，从 completed 取 `call_id/is_error` 和可选 `duration_ms`，缺时长用时间戳差。当前离线解析没有单独处理 `tool_blocked`；历史失败计数和实时投影可能不同。 |
| `run_done`、`run_aborted`、`run_failed` | 终态，后两者标失败，failed 另读 `error`。有终态且有非零时间戳才入库；未完成的 run 可在后续启动再次回放。 |

执行结果页通过执行绑定的轮次和对话查找录制。文件列表消费同一 `run_id` 的 `tool_completed`，事件含 `session_id` 时还须匹配会话。成功的内置 `write` 或 `edit` 提供 `payload.input.path`。忽略 `is_error` 和带 `non_execution` 的记录。同一执行者对同一路径的最后一次操作是完整 `write` 时，可下载录制的 `input.content` 原文。仅有 `edit` 或缺少完整写入内容时，只列文件名。Shell 命令和回复正文不参与文件提取。文件下载依赖轮次索引和完整可读的录制，单行扫描上限为 8 MiB。录制不可用时仍从平台执行库取结果正文。

按完整 session ID 归属；只有旧的、目录名以 `Z` 结尾的录制批次才回退到 UTC 秒匹配，同一秒有多个不同聊天归属候选时跳过。增量水位识别 `run_<数字>` 和 `run_<数字>_<UUID>`；低于水位且已存在完整轮次键的记录可跳过。守护进程 `-resync` 重置水位并重扫当前绑定可归属的日志。历史回放不从目录猜测一张已丢失登记的卡片。守护进程在启动同步后按 90 天清理观测库的旧轮次和事件。实时观测异步写库，队列满可丢弃观测；重建只能找回仍有归属且仍保留录制的已完成轮次。

## 6. 升级时怎样定位和验收

1. 记录旧版和候选版的源码 revision、实际二进制路径及 `go version -m <bin>`（源码构建可另记工作树状态）。先看第 1 节对应的上游变更；协议号相同时也要检查 RPC 语义、CLI 默认值和磁盘布局。每次核对从生产源码的 `exec.CommandContext`、`controlRequest(`、`s.send(`、`DeleteSaved(` 和对 `session.json`、`events.jsonl` 的访问入手；另查 Docker 入口和上游 `headless/{server,control,management,events,background_interactions}.go`，避免只按旧方法清单搜索。
2. 对新增可选字段，用旧、新两份脱敏帧验证同一解码路径。字段改型在 `session/` 做双读，回放格式改动在 `obs/` 保留旧样本；将新方法的能力检查和降级放在调用处。会话归属、模型参数和删除应答不可用猜测补齐。
3. 运行下列回归，先对旧二进制、再对候选二进制运行相同用例。两个真机测试均使用临时 HOME 和本机模拟模型服务，需允许本机回环端口。按实际部署选择 `cmd/headless` 或 `cmd/tui` 构建。

```sh
# 从 NekoDispatch 仓库根目录运行，两个源码仓库并列
go test -count=1 ./...
go -C ../NekoCode test -count=1 ./headless
candidate_dir=$(mktemp -d)
go -C ../NekoCode build -o "$candidate_dir/nekocode-headless" ./cmd/headless
REAL_NEKOCODE_BIN="$candidate_dir/nekocode-headless" go test -count=1 -v \
  -run '^(TestRealHeadlessImageAndResume|TestRealConversationModelIsolation)$' ./session ./router
```

| 如果上游改了 | 优先检查及验收结果 |
| --- | --- |
| 初始化、信封、FIFO、错误或终态 | [init 兼容](../session/init_frame_test.go)、[拒绝](../session/rejection_test.go)、[回复分流](../session/dashboard_reply_test.go)、[轮次隔离](../session/turn_isolation_test.go)。用两个排队输入及一个后台轮次检查不串回复，拒绝后队列能继续。 |
| 图片、cwd、CLI、恢复 | [真实图片与跨进程恢复](../session/real_resume_test.go)、[路由恢复异常](../router/session_lifecycle_test.go)。真机用例检查首轮模型请求含图片字节、恢复后 ID 相同且带回旧提示文本，还检查原生删除及再次恢复返回 `ErrResumeFailed`。它没有断言恢复后的模型请求再次包含图片字节。 |
| 模型列表或切换 | [真实模型隔离](../router/models_test.go)。同时检查模型服务实际收到的标识、同卡另一对话、重启后首条消息和全局配置文件字节。 |
| 上下文、工具、运行投影 | [观测与超时降级](../session/observe_test.go)、[同名工具关联](../session/merge_callid_test.go)。投影缺失时聊天仍完成，晚到响应不重复结算。 |
| 审批、提问、后台交互 | [宿主审批策略](../session/dashboard_reply_test.go)验证按来源放行或拒绝；上游 `headless/server_test.go` 的 `TestPermissionAndQuestionRoundTrip` 与 `headless/background_interactions_test.go` 验证应答和后台交互生命周期。 |
| 删除 ACK、绑定或目录布局 | [卡片生命周期](../router/cards_test.go) 使用模拟子进程。发布候选的破坏性验证应在临时 HOME/工作区中新建一张含两段对话的卡和独立对照卡，经面板删除后验证两个目标目录消失、对照会话仍能恢复，以及失败后可按原目标重试。 |
| 录制格式和历史正文 | [离线回放夹具](../obs/rebuild_test.go)。用候选版生成真实 run，在隔离数据目录保留绑定、从空观测库重建，核对输入/最终回复、用量及完整轮次键；第二次同步应无重复。现有 [TestRebuildRealRuns](../obs/rebuild_real_test.go) 指向旧 `~/.nekocode/runs` 且可跳过，不能单独证明当前布局可回放。 |

本次基线已运行 NekoDispatch 常规测试、NekoCode 的 headless 包测试，以及上述两个本地模拟模型的跨项目用例。跨项目用例分别使用已安装的 TUI 二进制和由当前 NekoCode 工作树构建的 headless 二进制。另外用临时 HOME、空观测库和本机模拟模型核验了三个真实 session：首次同步还原 3 个轮次，第二次新增 0 个，每轮输入和最终回复均可从详情读取；删除双对话卡片后两个目标目录都消失，对照卡仍以原 session ID 恢复并完成下一轮。此项为本次隔离验证，后续升级按上表复验。复核时还验证了空文本仅收到带 UUID 的拒绝、配置键与底层模型回显可以不同、配置内容相同但启动可将 0644 调整为 0600，以及重复删除同一缺失目标均得到匹配 ACK。
