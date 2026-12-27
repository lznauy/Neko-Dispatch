# NekoDispatch

**English** · [简体中文](README.zh-CN.md) · [v0.3.7 release notes](docs/releases/v0.3.7.md)

NekoDispatch is a self-hosted task dashboard for NekoCode. Pick a repository in your browser and ask an agent to read code, edit files, or write a report. NekoCode runs on your host. Dispatch routes each request to its workspace and keeps the conversation, execution result, and delivery status together.

For example, ask an agent to write a weekly report from the last seven days of Git commits. Once the report looks right, save the prompt and role as a template and schedule it to run every week. Each report gets its own conversation on the same task card. You can also have Dispatch send it to a WeCom direct chat.

![NekoDispatch overview showing a week of token usage, the busiest interval, and live task cards](docs/screenshots/overview.png)

*The overview uses sample data. Select a bar to see input tokens, output tokens, and completed turns for that interval.*

## Quick start

Install NekoCode and configure a model under the account that will run Dispatch. The recommended executable is `nekocode-headless`. If you installed it elsewhere, set `NEKOCODE_BIN` to its path. [NekoCode repository](https://github.com/lznauy/NekoCode)

```sh
nekocode-headless role list --json
nekocode-headless model list --json
```

Once both commands list the available roles and models, choose one of the following ways to start Dispatch.

### Install a release on Linux or macOS

The installer downloads the latest release for amd64 or arm64 and installs it in `/usr/local/bin` by default.

```sh
curl -fsSL https://raw.githubusercontent.com/lznauy/wecom-bot/main/install.sh | sh
nekodispatch -obs-addr 127.0.0.1:8766 -obs-chat
```

To pin a release, replace `| sh` with `| sh -s -- v0.3.7`, substituting the tag you want. The `-obs-chat` flag enables writes for this local dashboard.

### Build from source

From the repository root, use Go 1.26 or later.

```sh
go build -o nekodispatch .
./nekodispatch -obs-addr 127.0.0.1:8766 -obs-chat
```

### Create your first task

You only need a browser and a configured NekoCode runtime for this walkthrough. The dashboard opens in English. Use the language switch at the top right of the dashboard or sign-in page to select Simplified Chinese. This browser remembers your choice. [Open the local dashboard](http://127.0.0.1:8766/)

1. To work on an existing project, open **Workspace → Add custom workspace** and select its directory. For a scratch task, skip this step.
2. Open **Tasks → New task** and enter a name. Choose your workspace, then a role. Choose **Default workspace** to give the task its own directory.
3. In the first conversation, ask “Read the current directory and tell me how to run this project.” Reply in the same conversation to follow up, or start another conversation on the card for a fresh context.

![A sample task conversation with the request, the agent’s weekly report, and the reply box](docs/screenshots/task-conversation.png)

*The report draft and editorial review have separate conversations on this card. Both use the same workspace.*

## Workspaces, roles, and templates

| Choice | Where to set it | What it controls |
| --- | --- | --- |
| Workspace | New task | The directory where the agent works. Conversations on a task share files and keep separate chat histories. Several tasks can use the same custom workspace. |
| Role, model, and reasoning effort | Conversation toolbar | Choose a workspace first to discover its project roles. Switch roles, models, or reasoning effort (when supported by the active model) while the conversation is idle to apply the change on the next turn. |
| Task template | Templates and roles | Save a prompt with a global role that can run independently. Run it manually or reference it from a schedule or event rule. Dispatch records the template version when it queues each run. |
| Connection and trigger rule | Triggers and connections | A connection holds the settings for a bot or external service. A rule selects the messages or events to handle, the workspace, and the instructions. A dashboard-only schedule can run on its own. |

Deleting a task removes its default workspace from the catalog once no references remain. Startup also clears unused default registrations left by older versions. Directories, files, and custom workspaces are preserved.

### Where roles come from

Open **Templates and roles → Agent roles** to see global roles. Dispatch discovers role packages through NekoCode, which resolves their tools, skills, and MCP dependencies at run time.

| Source | Example | Availability |
| --- | --- | --- |
| Default agent and built-in roles | Default Agent, `builtin/coder`, `builtin/explore` | Available to conversations and templates. Super Agent reserves `builtin/executor` for delegated work. |
| User role | `~/.nekocode/roles/reviewer/role.yaml` | Every workspace under the service account can use `user/reviewer`. |
| Project role | `<project>/.nekocode/roles/reviewer/role.yaml` | Tasks bound to that workspace can select `project/reviewer`. Keep the package with the project. |

On the roles page, **New role** creates a user role package. **Edit role YAML** edits the package itself. **Edit runtime configuration** sets the extra instructions, model preferences, and tool approvals Dispatch applies when running it. Deleting an unreferenced user role moves its package to `~/.nekocode/removed-roles/`. If a role is missing, run `nekocode-headless role list` from the project directory as the service account.

## Ways to start a task

| Source | How to start | Where the result goes |
| --- | --- | --- |
| Dashboard | Send a message, upload an attachment, or run a saved template. | Continue on the task card. Repeated manual runs of a template get separate conversations on the same card. |
| WeCom (企业微信) | Add a bot in connection management, then create a rule for direct messages, group @mentions, or both. | The same bot continues the conversation for that chat and replies in WeCom. It accepts images and transcribed voice messages. Send `/file README.md` to retrieve a workspace file. |
| Schedule | Choose a workspace and a template or prompt. Pick a local date and time for a one-off run, or an interval for recurring runs. | Each run gets a conversation on the schedule’s card. Keep results in the dashboard or send them to a known WeCom direct chat. Recurring schedules first run after a full interval. **Run now** adds an extra run and preserves the schedule. |
| Webhook | Create a connection and a rule, for example to draft release notes on `release.published`. | Dispatch groups events from the same source by `subject`. Rules can continue a conversation or start a new one. Callers can poll for results or configure a callback. |
| External ticket | Post a ticket ID, event ID, and message to `POST /api/external/{sourceID}/executions`. | Events for a ticket continue its conversation. Callers can poll or receive a callback. If delivery fails, resend the saved result. |
| Agent-to-Agent (A2A) | Another agent discovers Dispatch through its Agent Card and submits a text task. | Poll for status and artifacts by task ID. Reuse the `contextId` to continue. The run is also visible in the dashboard. |

A trigger can use a registered custom workspace or give each new task a private directory. Changing the workspace on a rule affects future tasks.

Use **Tests and deliveries** on a webhook to preview the matching rule and task with a sample payload. This preview makes no model call. A schedule trial (**Trial**) runs the model and tools for the selected time and saves the draft in the dashboard. [Trigger configuration and request examples (Chinese)](docs/ACTIVATION_SOURCES.md)

## Review results and troubleshoot runs

- Filter **Tasks** by source or tag. Open a conversation to inspect messages, attachments, and tool calls. For an automated task, **All runs** shows each run’s instructions, result, delivery status, and captured file versions.
- On a completed result, choose **Hand off to another role** to hand it off. Select a role and the file versions it needs, then add your instructions. The reviewer gets a new conversation in the same workspace.
- Use **Overview** to see activity, token use, latency, and items needing attention for a time range. **Turns** shows the input and final reply for a turn. **Events** records process starts, idle shutdowns, and errors. You can record your findings on an interrupted run or retry a failed notification.
- Use `/healthz` for health checks and `/metrics` for Prometheus metrics. For protocol frames, session recovery, snapshots, and how statistics are counted, see the [NekoCode integration contract (Chinese)](docs/NEKOCODE_CONTRACT.md).

## Configuration and deployment

New installations keep configuration and task data in `~/.nekodispatch/`. An existing installation using `~/.wecom-bot/` keeps that directory. Set `NEKODISPATCH_DATA_DIR` to choose a location explicitly. Dispatch reads `config.json` from the data directory unless you pass `-config`. Restart after editing the file. Connections and rules saved in the dashboard take effect immediately.

For a writable local dashboard, save the following as `config.json`. The [full example](config.example.json) includes the WeCom fields.

```json
{
  "dashboard": { "listen": "127.0.0.1:8766", "allow_writes": true },
  "channels": []
}
```

| Setting | Purpose |
| --- | --- |
| `dashboard.listen`, `dashboard.token`, `dashboard.allow_writes` | Defaults to a read-only dashboard at `127.0.0.1:8766`. Enabling writes allows changes to tasks and project files. A writable listener on a non-loopback address requires a dashboard token. |
| `runtime.binary` | Path to the NekoCode executable. Models, credentials, and roles come from the service account’s NekoCode configuration. |
| `runtime.workdir`, `runtime.shared_workdir` | The former sets the parent directory for task-specific workspaces. The latter sets a shared directory for manual, WeCom, and scheduled tasks without an explicit binding. |
| `runtime.idle_timeout`, `runtime.max_concurrent_executions` | Idle processes stop after 10 minutes by default and resume on the next message. The persistent queue runs up to four executions concurrently by default and serializes runs within a conversation. |
| `channels` | One entry per WeCom, webhook, external ticket, or A2A source. Give each HTTP source its own token. |

Relative paths in the config resolve from the config file’s directory. Dispatch uses `NEKODISPATCH_*` environment variables and supports the legacy `WECOM_*` names. WeCom credentials can still use `WECOM_BOT_ID` and `WECOM_BOT_SECRET`. When a config file is loaded, `channels` supplies the bot list. When migrating to multiple bots, set the top-level `legacy_bot_id` to the original bot ID if older tasks have no bot ID. Back up the data directory, workspaces, and the service account’s NekoCode configuration and session directories together.

### Docker Compose

The provided Compose file mounts a sibling `../NekoCode` checkout and builds NekoCode from source on first start. Make the model configuration, credentials, and roles available to the container’s runtime account, for example by mounting the required files under `/root/.nekocode/`.

Place the Dispatch config at `./data/config.json` on the host. Set `dashboard.listen` to `0.0.0.0:8766` inside the container. If you enable writes, set `dashboard.token` as well. Compose publishes the port on the host’s loopback interface by default.

```sh
docker compose up -d --build
docker compose logs -f
```

Compose mounts Dispatch data, workspaces, NekoCode sessions, and images on the host. Set `runtime.workdir` to `/app/workspace` to reuse an existing Docker workspace. [Compose file and mount paths](docker-compose.yml)

### Delegate tasks with A2A

**Receive a task from another agent.** Add this source to `channels`, replace the token, and restart. Each deployment publishes one Agent Card. Set `public_url` to the address callers can reach. The optional `definition_id` and `workspace_id` bind a template and workspace.

```json
{
  "type": "a2a",
  "id": "review-desk",
  "token": "replace-with-a-dedicated-random-token",
  "public_url": "http://127.0.0.1:8766/a2a",
  "approve_tools": []
}
```

Set `DISPATCH_A2A_TOKEN` on the caller to the same token, then discover the agent and send a request.

```sh
curl http://127.0.0.1:8766/.well-known/agent-card.json
curl http://127.0.0.1:8766/a2a/message:send \
  -H "Authorization: Bearer $DISPATCH_A2A_TOKEN" \
  -H 'A2A-Version: 1.0' -H 'Content-Type: application/a2a+json' \
  -d '{"configuration":{"returnImmediately":true},"message":{"role":"ROLE_USER","messageId":"review-1","parts":[{"text":"Summarize this week’s changes"}]}}'
```

Poll `GET /a2a/tasks/{id}` with the same token. Read `artifacts[].parts[].text` when the task completes. Use `POST /a2a/tasks/{id}:cancel` to cancel a queued task. The inbound adapter supports A2A 1.0 HTTP+JSON text messages and polling.

**Send work to another agent.** Register the peer’s address and token environment variable in the service account’s `~/.nekocode/.a2a.json`. Start a new Standard conversation with the default role and ask it to delegate to `reviewer`.

```json
{
  "agents": {
    "reviewer": { "base_url": "http://127.0.0.1:8766", "bearer_token_env": "DISPATCH_A2A_TOKEN" }
  }
}
```

### Connect a ticket system

Add an `external` source to `channels` and restart. To receive completion notifications, also set `callback_url` and `callback_token`.

```json
{ "type": "external", "id": "helpdesk", "token": "replace-with-a-dedicated-random-token", "approve_tools": [] }
```

Set `HELPDESK_TOKEN` to this source’s token and submit a ticket event.

```sh
curl -i http://127.0.0.1:8766/api/external/helpdesk/executions \
  -H "Authorization: Bearer $HELPDESK_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"ticket_id":"OPS-42","event_id":"OPS-42-open","text":"Summarize the reproduction steps for this ticket"}'
```

The first submission returns HTTP `202`. Poll the URL in the `Location` header with the same token. Resending the same event returns the original execution. To add a message to the ticket, keep the `ticket_id` and supply a new `event_id`.
