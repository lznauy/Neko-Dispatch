package daemon

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"nekodispatch/cards"
	"nekodispatch/external"
	"nekodispatch/internal/execution"
	"nekodispatch/internal/platform"
	"nekodispatch/obs"
	"nekodispatch/router"
	"nekodispatch/session"
	"nekodispatch/web"
	"nekodispatch/wecom"
)

func dataDir() string { return platform.DataDir() }

// statsDir resolves where the observability database lives. An explicit
// -stats-dir wins; otherwise it sits beside the session map in the data dir.
func statsDir(cfg config) string {
	if cfg.statsDir != "" {
		return cfg.statsDir
	}
	return dataDir()
}

// nekocodeSessionsDir is NekoCode's session root. Each session keeps its
// recorded runs at <session>/runs/, so this is the directory a rebuild walks:
// the session id is part of the path rather than inferred from a batch name.
func nekocodeSessionsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".nekocode", "sessions")
}

// syncTurns folds NekoCode's recorded runs into the observability store.
//
// The store is an index over that history, not the record itself, so deleting
// obs.db must not lose turns: whatever the chat → session map still claims is
// replayed here. Two cases matter — a lost database replays everything, and a
// database that merely missed some runs (another client, a restart) catches up
// from the watermark. Runs belonging to sessions no chat owns (TUI sessions)
// are skipped, and rows already present are left untouched, so this is safe on
// every start.
func syncTurns(ctx context.Context, store *obs.Store, rt *router.Router, forceFull bool) {
	owners := rt.SessionOwners()
	if len(owners) == 0 {
		log.Printf("会话映射为空，跳过历史同步")
		return
	}
	dir := nekocodeSessionsDir()
	if dir == "" {
		return
	}
	if forceFull {
		if err := store.ResetSyncWatermark(ctx); err != nil {
			// Continuing would read the old watermark and silently do an
			// incremental pass, which is the opposite of what -resync asks for.
			log.Printf("重置同步水位失败，跳过本次历史同步: %v", err)
			return
		}
	}
	start := time.Now()
	res, err := obs.RebuildTurns(ctx, store, dir, owners)
	if err != nil {
		log.Printf("同步历史轮次失败: %v", err)
		return
	}
	mode := "增量"
	if res.Full {
		mode = "全量重建"
	}
	// Always log, even with nothing new: silence here once hid a rebuild that
	// never ran.
	log.Printf("%s同步完成：扫描 %d 个 run，写入 %d 条轮次，耗时 %v",
		mode, res.Scanned, res.Restored, time.Since(start).Round(time.Millisecond))
}

// Run starts the configured channels and dashboard until the daemon receives a stop signal.
func Run() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[nekodispatch] ")
	cfg, err := loadConfig()
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		log.Fatalf("配置错误: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Recovery assigns interrupted work on behalf of the sole owner of this
	// data directory. Never recover another running daemon's executions.
	if err := os.MkdirAll(dataDir(), 0700); err != nil {
		log.Fatalf("数据目录不可用: %v", err)
	}
	lock, err := os.OpenFile(filepath.Join(dataDir(), ".daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		log.Fatalf("无法打开数据目录锁: %v", err)
	}
	defer lock.Close()
	if err = lockDataDir(lock); err != nil {
		log.Fatalf("无法独占数据目录 %s: %v", dataDir(), err)
	}
	registry, err := cards.Open(dataDir())
	if err != nil {
		log.Fatalf("任务存储不可用: %v", err)
	}
	defer registry.Close()
	registry.SetGlobalRoleValidator(func(ctx context.Context, id string) error {
		catalog, err := session.DiscoverRoles(ctx, cfg.bin, "")
		if err != nil {
			return err
		}
		if catalog.CanStart(id) {
			return nil
		}
		return fmt.Errorf("%w：%s 不支持作为主角色启动", cards.ErrDefinition, id)
	})
	if err = registry.RecoverExecutions(ctx); err != nil {
		log.Fatalf("恢复外部执行状态: %v", err)
	}
	clients := make(map[string]*wecom.Client, len(cfg.channels))
	var ids []string
	for _, ch := range cfg.channels {
		clients[ch.BotID] = wecom.New(ch.BotID, ch.Secret)
		ids = append(ids, ch.BotID)
	}
	policies := make(map[string]router.ExternalPolicy, len(cfg.externalSources))
	for _, src := range cfg.externalSources {
		policies[src.Instance()] = router.ExternalPolicy{Workspace: src.Workspace, ApproveTools: src.ApproveTools}
	}
	rt := router.New(router.Options{ExternalPolicies: policies,
		Cards: registry,
		Session: session.Options{
			Bin: cfg.bin,
		},
		Channels:      clients,
		WorkDirBase:   cfg.workDirBase,
		SharedWorkDir: cfg.sharedDir,
		DataDir:       dataDir(),
		// 恢复前校验会话快照仍在，避免空会话被 NekoCode 删除后映射悬空。
		NekocodeSessionsDir: nekocodeSessionsDir(),
		IdleTimeout:         cfg.idleTimeout,
	}, nil)
	registry.SetWorkspaceResolver(rt.WorkspacePath)
	defer rt.Close()
	// 空闲会话的子进程会被回收，避免长时间运行后堆积进程。
	rt.StartIdleReaper()

	// 本地观测面板默认只读，任务对话使用同一个 daemon 生命周期。
	live := obs.NewLive()
	conn := obs.NewConn(ids)
	store, err := obs.OpenStore(context.Background(), statsDir(cfg), live)
	if err != nil {
		log.Printf("观测统计库不可用（面板只显示实时状态）: %v", err)
	} else {
		defer func() {
			// Exit callbacks persist observations, so drain sessions before storage.
			rt.Close()
			if err := store.Close(); err != nil {
				log.Printf("关闭统计库: %v", err)
			}
		}()
		store.SetAttachmentRoot(filepath.Join(dataDir(), "attachments"))
		// 统计库是派生数据：删掉后从 NekoCode 的记录重放，历史轮次即可恢复。
		syncTurns(ctx, store, rt, cfg.resync)
		store.Prune(90)
	}
	rt.SetObservability(store, live)
	if err := rt.ImportCards(ctx); err != nil {
		log.Fatalf("迁移任务失败: %v", err)
	}
	if err := rt.BackfillWorkspaces(ctx); err != nil {
		log.Fatalf("迁移历史工作区失败: %v", err)
	}
	if err := registry.BindLegacy(ctx, cfg.legacyBotID, ids); err != nil {
		log.Fatalf("企微会话归属: %v", err)
	}
	manager := newChannelManager(ctx, cfg, rt, registry, conn, clients, wecom.NewChatLookup)
	defer manager.close()
	var connections sync.WaitGroup
	queue := execution.NewQueue(registry)
	startSchedules(ctx, &connections, registry, rt, queue, manager)
	if cfg.obsAddr != "" {
		srv := obs.NewServer(store, live, conn, cfg.obsToken, nekocodeSessionsDir(), web.Assets())
		actions := obs.CardActions{SessionBindings: rt.SessionBindings, BoundSession: rt.BoundSession, DefaultWorkspace: rt.DefaultWorkspace, WorkspacePath: rt.WorkspacePath}
		actions.RolePackages = func(ctx context.Context, project string) (session.RoleCatalog, error) {
			return session.DiscoverRoles(ctx, cfg.bin, project)
		}
		if cfg.obsChat {
			actions.Interrupt = rt.Interrupt
			actions.Models = rt.Models
			actions.SetRole = rt.ChangeRole
			actions.SetModel = func(req context.Context, key, id string, model, effort *string) (cards.ConversationModel, error) {
				return rt.ChangeModelSelection(ctx, req, key, id, model, effort)
			}
			actions.CanBindWorkspace = rt.CanBindWorkspace
			actions.BindWorkspace = rt.BindWorkspace
			actions.Delete = rt.DeleteCard
			actions.DeleteConversation = rt.DeleteConversation
			actions.NewConversation = rt.NewConversation
			actions.Ask = func(req context.Context, key, id, text string, files []session.Attachment, preview session.PreviewHandler) (session.TurnRecord, error) {
				return rt.Submit(ctx, req, router.Submission{Source: cards.Dashboard, Key: key, CardID: id, Text: text, Attachments: files, Preview: preview})
			}
		}
		srv.SetCards(registry, actions)
		srv.SetDefinitionWake(queue.Wake)
		srv.SetChannels(manager, cfg.obsChat && !cfg.botFlags)
		service := external.New(registry, cfg.externalSources, func(ctx context.Context, e cards.Execution) (session.TurnRecord, error) {
			return rt.Submit(ctx, ctx, router.Submission{Source: cards.External, Key: e.Key, CardID: e.CardID, InputID: e.ID, Text: e.Prompt, Policy: e.Policy})
		})
		wait := service.StartWithQueue(ctx, queue)
		defer wait()
		srv.SetExternal(service)
		manager.external = service
		connections.Go(func() {
			log.Printf("观测面板: http://%s", cfg.obsAddr)
			if err := srv.Serve(ctx, cfg.obsAddr); err != nil {
				log.Printf("观测面板退出: %v", err)
				if !cfg.hasEnabledBot() {
					stop()
				}
			}
		})
	}

	waitExecutions := queue.Start(ctx, cfg.maxConcurrent)
	<-ctx.Done()
	waitExecutions()
	connections.Wait()
	log.Printf("正在退出，活跃会话: %d", rt.Count())
	// Close waits for subprocess exit callbacks before the store is drained.
	rt.Close()
}

func serveWeCom(ctx, lifetime context.Context, ch channelConfig, client *wecom.Client, rt *router.Router, status *obs.Conn, nameWake chan<- struct{}, reg *cards.Registry, routing func() *channelConfig) {
	var callbacks sync.WaitGroup
	defer callbacks.Wait()
	backoff := time.Second
	for ctx.Err() == nil {
		err := client.Serve(ctx, func() {
			backoff = time.Second
			status.SetBot(ch.BotID, true, nil)
			log.Printf("企微 %s 已连接", ch.BotID)
		}, func(_ context.Context, reqID string, msg wecom.Message) {
			if msg.EventType == "" && msg.ChatType == "single" && msg.FromUserID != "" && (msg.BotID == "" || msg.BotID == ch.BotID) {
				if err := reg.ObservePrivateContact(ctx, ch.BotID, msg.FromUserID); err != nil && ctx.Err() == nil {
					log.Printf("登记企微私聊收件人失败: %v", err)
				}
			}
			msgConfig := routing()
			if msg.EventType == "" && !msgConfig.acceptsMessage(msg) {
				return
			}
			callbacks.Go(func() {
				rt.DispatchWeComCallback(lifetime, ctx, ch.BotID, msgConfig.Names, reqID, msg, msgConfig.DefinitionID, msgConfig.WorkspaceID)
				if (msg.IsGroup() || (msg.ChatType == "single" && msg.FromUserID != "")) && (msg.BotID == "" || msg.BotID == ch.BotID) {
					select {
					case nameWake <- struct{}{}:
					default:
					}
				}
			})
		})
		status.SetBot(ch.BotID, false, err)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, wecom.ErrSuperseded) {
			log.Printf("企微 %s 连接被取代，停止该渠道", ch.BotID)
			return
		}
		log.Printf("企微 %s 连接断开: %v，%v 后重连", ch.BotID, err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (ch channelConfig) acceptsMessage(msg wecom.Message) bool {
	if ch.MessageScope != "" && ch.MessageScope != "both" && msg.ChatType != ch.MessageScope {
		return false
	}
	return msg.IsGroup() || (msg.ChatType == "single" && msg.FromUserID != "")
}
