// wecom-bot daemon：维持企业微信机器人连接，按群聊路由到独立 session
// （每个群一个 nekocode --headless 子进程）。
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wecom-bot/obs"
	"wecom-bot/router"
	"wecom-bot/session"
	"wecom-bot/web"
	"wecom-bot/wecom"
)

type config struct {
	botID       string
	botNames    string
	secret      string
	bin         string
	workDirBase string
	sharedDir   string
	obsAddr     string
	obsToken    string
	statsDir    string
	idleTimeout time.Duration
	resync      bool
}

func loadConfig() (config, error) {
	var cfg config
	flag.StringVar(&cfg.botID, "bot-id", os.Getenv("WECOM_BOT_ID"), "企业微信机器人 BotID（或 WECOM_BOT_ID）")
	flag.StringVar(&cfg.botNames, "bot-names", os.Getenv("WECOM_BOT_NAMES"), "机器人显示名称及别名，逗号分隔（用于精确剥离群聊提及）")
	flag.StringVar(&cfg.secret, "secret", os.Getenv("WECOM_BOT_SECRET"), "企业微信机器人 Secret（或 WECOM_BOT_SECRET）")
	flag.StringVar(&cfg.bin, "bin", envOr("NEKOCODE_BIN", "nekocode-tui"), "nekocode CLI 可执行文件")
	flag.StringVar(&cfg.workDirBase, "workdir", os.Getenv("WECOM_WORKDIR"), "每群独立工作目录的父目录；不设置则用进程当前目录")
	flag.StringVar(&cfg.sharedDir, "shared-workdir", os.Getenv("WECOM_SHARED_WORKDIR"), "所有群共用的已存在工作区（设置后忽略 -workdir 的按群划分）")
	flag.StringVar(&cfg.obsAddr, "obs-addr", envOr("WECOM_OBS_ADDR", "127.0.0.1:8766"), "观测面板监听地址；设为空则关闭")
	flag.StringVar(&cfg.obsToken, "obs-token", os.Getenv("WECOM_OBS_TOKEN"), "观测面板 Bearer token（可选）")
	flag.StringVar(&cfg.statsDir, "stats-dir", envOr("WECOM_STATS_DIR", ""), "观测统计库目录；默认 ~/.wecom-bot（可用 WECOM_DATA_DIR 覆盖）")
	flag.BoolVar(&cfg.resync, "resync", false, "启动时忽略同步水位，全量重放历史 run（修复统计库用）")
	flag.DurationVar(&cfg.idleTimeout, "idle-timeout", 0, "会话空闲多久后结束子进程（默认 10m；0 用默认值，负数表示不回收）。下条消息会以 --resume 恢复会话")
	flag.Parse()
	if cfg.botID == "" || cfg.secret == "" {
		return cfg, errors.New("缺少凭证：请设置 -bot-id/-secret 或 WECOM_BOT_ID/WECOM_BOT_SECRET")
	}
	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// dataDir is where wecom-bot keeps state that must outlive the checkout: the
// observability database and the chat → session mapping. Keeping both under
// $HOME means deleting or re-cloning the source tree no longer wipes history,
// and every launch from any directory reads the same records.
//
// WECOM_DATA_DIR overrides the location; a relative value resolves against the
// user's home so it never depends on the current working directory.
const defaultDataDir = ".wecom-bot"

func dataDir() string {
	if dir := strings.TrimSpace(os.Getenv("WECOM_DATA_DIR")); dir != "" {
		if filepath.IsAbs(dir) {
			return dir
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, dir)
		}
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		// No home directory (unusual container): fall back to the process
		// directory rather than failing to start.
		return defaultDataDir
	}
	return filepath.Join(home, defaultDataDir)
}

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

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[wecom-bot] ")
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("配置错误: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := wecom.New(cfg.botID, cfg.secret)
	rt := router.New(router.Options{
		Session: session.Options{
			Bin: cfg.bin,
		},
		BotNames:      strings.FieldsFunc(cfg.botNames, func(r rune) bool { return r == ',' || r == '，' }),
		WorkDirBase:   cfg.workDirBase,
		SharedWorkDir: cfg.sharedDir,
		DataDir:       dataDir(),
		// 恢复前校验会话快照仍在，避免空会话被 NekoCode 删除后映射悬空。
		NekocodeSessionsDir: nekocodeSessionsDir(),
		IdleTimeout:         cfg.idleTimeout,
	}, client)
	defer rt.Close()
	// 空闲会话的子进程会被回收，避免长时间运行后堆积进程。
	rt.StartIdleReaper()

	// 本地观测面板：只读，默认绑定 127.0.0.1，远程访问走 SSH 转发。
	live := obs.NewLive()
	conn := &obs.Conn{}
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
		// 统计库是派生数据：删掉后从 NekoCode 的记录重放，历史轮次即可恢复。
		syncTurns(ctx, store, rt, cfg.resync)
		store.Prune(90)
	}
	rt.SetObservability(store, live)
	if cfg.obsAddr != "" {
		srv := obs.NewServer(store, live, conn, cfg.obsToken, nekocodeSessionsDir(), web.Assets())
		go func() {
			log.Printf("观测面板: http://%s", cfg.obsAddr)
			if err := srv.Serve(ctx, cfg.obsAddr); err != nil {
				log.Printf("观测面板退出: %v", err)
			}
		}()
	}

	// WS 重连循环：认证后接收消息并路由；被踢下线则放弃。
	go func() {
		backoff := time.Second
		for {
			err := client.Serve(ctx,
				func() { backoff = time.Second; conn.Set(true, nil); log.Printf("已连接企业微信") },
				func(msgCtx context.Context, reqID string, msg wecom.Message) {
					go rt.Dispatch(msgCtx, client, reqID, msg)
				})
			conn.Set(false, err)
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, wecom.ErrSuperseded) {
				log.Fatalf("连接被取代：同一 BotID 存在另一个客户端连接")
			}
			log.Printf("连接断开: %v，%v 后重连", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}()

	<-ctx.Done()
	log.Printf("正在退出，活跃会话: %d", rt.Count())
	// Close waits for subprocess exit callbacks before the store is drained.
	rt.Close()
}
