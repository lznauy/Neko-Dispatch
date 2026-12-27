# NekoDispatch

[English](README.md) · **简体中文** · [v0.3.7 版本说明](docs/releases/v0.3.7.md)

NekoDispatch 是 NekoCode 的自托管任务后台。在浏览器里选一个仓库，就能让 Agent 读代码、修改文件或写报告。NekoCode 在部署机器上执行，NekoDispatch 把请求送到对应的工作区，并保存对话、执行结果和投递状态。

比如，让 Agent 根据最近七天的 Git 提交写一份周报。把指令和角色存成模板，设为每周运行，每期周报就会出现在同一张任务卡里，各有一段独立对话。你也可以把结果自动发到指定的企微私聊。

![NekoDispatch 概览，展示一周的 Token 用量、峰值时段和实时任务卡](docs/screenshots/overview-zh-CN.png)

*概览页使用示例数据。选择图中的柱子可以查看该时段的输入、输出和完成轮次。*

## 在本机跑起来

先用运行服务的账户安装 NekoCode，并配置一个可用模型。推荐使用 `nekocode-headless`。如果装在其他路径，可用 `NEKOCODE_BIN` 指定可执行文件。[NekoCode 项目](https://github.com/lznauy/NekoCode)

```sh
nekocode-headless role list --json
nekocode-headless model list --json
```

确认两个命令都能列出可用项后，选择下面任意一种方式启动 Dispatch。

### 一键安装（Linux / macOS）

在终端执行以下命令。脚本会根据系统和架构（amd64 或 arm64）下载最新发布版的 NekoDispatch，默认安装到 `/usr/local/bin`。

```sh
curl -fsSL https://raw.githubusercontent.com/lznauy/wecom-bot/main/install.sh | sh
```

需要固定版本时，在命令末尾将 `| sh` 换成 `| sh -s -- v0.3.7`。安装后，运行以下命令启动可写的本地后台。

```sh
nekodispatch -obs-addr 127.0.0.1:8766 -obs-chat
```

### 从源码运行

在仓库根目录使用 Go 1.26 或更高版本编译并启动。

```sh
go build -o nekodispatch .
./nekodispatch -obs-addr 127.0.0.1:8766 -obs-chat
```

### 创建第一个任务

首次体验只需要浏览器和已配置的 NekoCode。打开[本机管理后台](http://127.0.0.1:8766/)。界面默认使用英文。点击右上角的「简体中文」即可切换，登录页也有相同入口。浏览器会记住语言选择。

1. 在「工作区 → 添加自定义工作区」选择一个项目目录。只想临时试用时，可以跳过这一步。
2. 在「任务 → 新建任务」填写名称，先选工作区，再选对话角色。临时任务选「默认工作区」，系统会为它分配专属目录。
3. 在初始对话里发送「读一下当前目录，告诉我这个项目怎么启动」。可以在原对话继续追问，也可以在同一任务里新开对话，用独立的上下文处理另一件事。

![周报任务中的示例对话，展示请求、Agent 生成的周报和回复框](docs/screenshots/task-conversation-zh-CN.png)

*这张任务卡把周报草稿和编辑复核放在两段对话里，二者使用同一工作区。*

## 工作区、角色和模板怎么选

| 你要决定的事 | 在哪里设置 | 生效范围 |
| --- | --- | --- |
| Agent 在哪个目录工作 | 新建任务时选**工作区** | 任务创建后固定使用这个目录。任务内的对话共享文件，各自保留聊天上下文。多个任务可以选择同一个自定义工作区。 |
| 这段对话由谁执行 | 对话工具栏选**角色**、模型与思考强度 | 先选工作区，才能列出其中的项目角色。对话空闲时可切换角色、模型或思考强度（当前模型支持时显示），下一轮使用新选择。 |
| 哪条指令需要反复执行 | 在「模板与角色」建**任务模板** | 模板保存任务指令和一个可独立运行的全局角色。可手动运行，也可由定时计划或消息、事件规则引用。入队时记录模板版本，日后能查到当时用的指令。 |
| 谁发来请求、什么时候执行 | 在「触发与连接」设置**连接**和**触发规则** | 连接保存机器人或业务系统的接入信息。规则决定哪些消息或事件创建任务、用哪个工作区和指令。仅在后台运行的定时计划可独立创建。 |

删除任务后，如果默认工作区已无引用，后台会移除它的登记。启动时也会清理旧版本遗留的无引用默认工作区登记。磁盘上的目录和文件、自定义工作区都会保留。

### 角色从哪里来

「模板与角色 → Agent 角色」展示全局可见的角色。NekoDispatch 通过 NekoCode 的角色目录发现角色包，使用时交给 NekoCode 解析工具、技能和 MCP 依赖。

| 角色来源 | 示例 | 在哪里可用 |
| --- | --- | --- |
| NekoCode 默认 Agent 和内置角色 | 默认 Agent、`builtin/coder`、`builtin/explore` | 普通对话和模板可选。Super Agent 的 `builtin/executor` 仅供 Super 委托执行。 |
| 用户角色 | `~/.nekocode/roles/reviewer/role.yaml` | 运行服务的账户下，所有工作区都能选择 `user/reviewer`。 |
| 项目角色 | `<项目>/.nekocode/roles/reviewer/role.yaml` | 只有绑定这个工作区的任务能选择 `project/reviewer`。项目角色随项目维护。 |

在角色页点「新建角色」会创建用户角色包。「编辑角色 YAML」修改包本身，「编辑运行配置」设置 Dispatch 使用它时的补充指令、模型偏好和工具审批。删除未被引用的用户角色包时，原目录会移到 `~/.nekocode/removed-roles/`。如果界面里找不到预期角色，可以用运行服务的账户进入项目目录，执行 `nekocode-headless role list` 核对。

## 哪些入口可以发起任务

| 入口 | 如何发起 | 结果在哪里 |
| --- | --- | --- |
| 管理后台 | 直接发消息、上传附件，或手动运行已保存的模板 | 在任务里续聊。手动多次运行同一模板时，历次执行归入同一任务，每次有独立对话。 |
| 企业微信 | 在「连接管理」添加机器人，再到「触发规则」设置处理私聊、群内 @ 或两者 | 同一机器人的同一聊天延续原对话，最终回复发回企微。支持图片、语音转写，发送 `/file README.md` 可取回工作区文件。 |
| 定时计划 | 选工作区，引用模板或直接填指令。一次性计划选本地日期和时间，周期计划经过一个完整间隔后首次自动运行 | 每次在计划的任务里单独保留对话。结果可留在后台，或发送给机器人已知的企微私聊。周期计划可用「立即执行」额外运行一次，后续排期照常。 |
| Webhook | 在「连接管理」创建 Webhook，再为事件类型配置规则，例如收到 `release.published` 时生成发布摘要 | 同一来源按业务对象 `subject` 归入任务。规则可选择续聊或另开对话，调用方可查询结果或配置回调。 |
| 外部工单 | 工单系统向 `POST /api/external/{来源ID}/executions` 提交工单号、事件 ID 和正文 | 同一工单继续原对话。调用方可轮询或接收回调，通知失败时可补发已保存的结果。 |
| A2A | 其他 Agent 通过 Agent Card 发现 Dispatch，发送文本任务 | 调用方按任务 ID 查询状态和产物，用同一 `contextId` 续聊。后台也能查看执行过程。 |

触发规则可以选择已登记的自定义工作区，也可以让新任务使用自己的默认目录。自动生成的目录归原任务专用。修改规则的工作区只影响以后新建的任务。

Webhook 的「测试与记录」可用样例预演会命中哪条规则、哪个任务，全程不调用模型。定时计划的「试跑」会真正调用模型和工具，按选定时间生成样稿，样稿只保存在后台。更多配置和请求示例见[触发源接入文档](docs/ACTIVATION_SOURCES.md)。

## 查看结果、复核和排查

- 在「任务」按来源或标签找到任务。打开对话可查看消息、附件和工具调用。自动执行的任务还提供「全部执行」，可逐次查看指令、结果、投递状态，以及录制中保留的输出文件版本。
- 在已完成的执行结果上点「交给其他角色」，选一个接手角色，勾选要交接的文件版本并填写要求。平台在同一工作区新开对话，例如让审查角色复核刚生成的改动。
- 「概览」展示所选时段的任务活动、Token 用量、耗时和待处理项。「轮次」查看一轮对话的输入与最终回复，「事件」查看进程启动、回收和异常。执行中断时可登记核实结论，通知失败时可单独补发。
- 服务提供 `/healthz` 健康检查和 Prometheus 格式的 `/metrics`。查看协议帧、会话恢复、快照和统计口径，请参阅 [NekoCode 集成契约](docs/NEKOCODE_CONTRACT.md)。

## 配置与部署

新安装默认在 `~/.nekodispatch/` 保存配置和任务数据。已有 `~/.wecom-bot/` 的部署会继续使用原目录，也可以设置 `NEKODISPATCH_DATA_DIR` 明确指定。配置文件默认为数据目录下的 `config.json`，可用 `-config` 指定其他位置。手动编辑配置文件后重启服务。在面板保存的连接和规则会立即生效。

仅使用本机后台时，可将以下内容保存为 `config.json`。企微配置字段见[完整示例](config.example.json)。

```json
{
  "dashboard": { "listen": "127.0.0.1:8766", "allow_writes": true },
  "channels": []
}
```

| 配置项 | 用途 |
| --- | --- |
| `dashboard.listen`、`dashboard.token`、`dashboard.allow_writes` | 默认监听 `127.0.0.1:8766`，后台只读。开启写入后可以操作任务及项目文件。非回环地址开启写入必须设置面板令牌。 |
| `runtime.binary` | 指定 NekoCode 可执行文件。模型、凭证和角色使用运行服务账户的 NekoCode 配置。 |
| `runtime.workdir`、`runtime.shared_workdir` | 前者指定各任务专属目录的父目录，后者为未单独绑定的手动、企微和定时任务指定共享目录。 |
| `runtime.idle_timeout`、`runtime.max_concurrent_executions` | 默认空闲 10 分钟回收子进程，下次发言恢复会话。持久化队列默认最多同时执行 4 项，同一对话内依次执行。 |
| `channels` | 每项配置一个企微、Webhook、外部工单或 A2A 来源。HTTP 来源分别使用独立令牌。 |

配置文件中的相对路径以配置文件所在目录为基准。平台环境变量使用 `NEKODISPATCH_*`，兼容旧的 `WECOM_*`。企微凭证仍可用 `WECOM_BOT_ID` 和 `WECOM_BOT_SECRET`。加载配置文件后，机器人列表以 `channels` 为准。单机器人升级为多机器人时，如有尚未归属 Bot ID 的历史任务，用顶层 `legacy_bot_id` 指明原机器人。备份时一并保存数据目录、工作区，以及运行账户的 NekoCode 配置和会话目录。

### Docker Compose

仓库提供的 Compose 文件把宿主机的 `../NekoCode` 挂载到容器，首次启动时从源码构建 NekoCode。先让容器内的运行账户能够读取模型配置、凭证和所需角色，例如将相应文件挂载到 `/root/.nekocode/` 下。

将 Dispatch 配置放在宿主机 `./data/config.json`。容器内的 `dashboard.listen` 应设为 `0.0.0.0:8766`，开启写入时同时设置 `dashboard.token`。Compose 默认只将端口发布到宿主机的回环地址。

```sh
docker compose up -d --build
docker compose logs -f
```

平台数据、工作区、NekoCode 会话和图片分别挂载到宿主机。沿用原 Docker 工作区时，将 `runtime.workdir` 设为 `/app/workspace`。挂载目录和端口见 [docker-compose.yml](docker-compose.yml)。

### 通过 A2A 派单

**接收其他 Agent 的任务。** 在 `channels` 数组添加以下来源，替换令牌并重启。每个部署发布一张 Agent Card。`public_url` 填调用方可访问的地址。可选的 `definition_id` 和 `workspace_id` 分别绑定模板和工作区。

```json
{
  "type": "a2a",
  "id": "review-desk",
  "token": "替换为独立的随机令牌",
  "public_url": "http://127.0.0.1:8766/a2a",
  "approve_tools": []
}
```

调用方将同一令牌放入环境变量 `DISPATCH_A2A_TOKEN`，即可发现 Agent 并提交请求。

```sh
curl http://127.0.0.1:8766/.well-known/agent-card.json
curl http://127.0.0.1:8766/a2a/message:send \
  -H "Authorization: Bearer $DISPATCH_A2A_TOKEN" \
  -H 'A2A-Version: 1.0' -H 'Content-Type: application/a2a+json' \
  -d '{"configuration":{"returnImmediately":true},"message":{"role":"ROLE_USER","messageId":"review-1","parts":[{"text":"总结本周变更"}]}}'
```

使用同一令牌请求 `GET /a2a/tasks/{id}`，完成后读取 `artifacts[].parts[].text`。排队中的任务可通过 `POST /a2a/tasks/{id}:cancel` 撤销。目前入站支持 A2A 1.0 HTTP+JSON 文本消息和轮询。

**让本机 NekoCode 向其他 Agent 派单。** 在运行账户的 `~/.nekocode/.a2a.json` 登记对端地址和令牌环境变量，然后新开默认角色的 Standard 对话，即可要求它把工作交给 `reviewer`。

```json
{
  "agents": {
    "reviewer": { "base_url": "http://127.0.0.1:8766", "bearer_token_env": "DISPATCH_A2A_TOKEN" }
  }
}
```

### 接入外部工单

在 `channels` 中添加 `external` 来源后重启。如果业务系统需要接收完成通知，可额外设置 `callback_url` 和 `callback_token`。

```json
{ "type": "external", "id": "helpdesk", "token": "替换为工单系统专用的随机令牌", "approve_tools": [] }
```

```sh
curl -i http://127.0.0.1:8766/api/external/helpdesk/executions \
  -H "Authorization: Bearer $HELPDESK_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"ticket_id":"OPS-42","event_id":"OPS-42-open","text":"整理这个工单的复现条件"}'
```

`HELPDESK_TOKEN` 填该来源的令牌。首次受理返回 `202`，携带同一令牌访问响应中的 `Location` 即可查询。原样重投同一事件会返回原执行。同一工单要追加消息，保留 `ticket_id`，换一个新的 `event_id`。
