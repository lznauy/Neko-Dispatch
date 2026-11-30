package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nekodispatch/external"
	"nekodispatch/internal/execution"
	"nekodispatch/internal/platform"
	"nekodispatch/obs"
)

type channelConfig struct {
	external.Source
	Type         string   `json:"type"`
	BotID        string   `json:"bot_id,omitempty"`
	Secret       string   `json:"secret,omitempty"`
	Names        []string `json:"names,omitempty"`
	MessageScope string   `json:"message_scope,omitempty"`
}

func validMessageScope(scope string) bool {
	return scope == "" || scope == "both" || scope == "group" || scope == "single" || scope == "none"
}

type config struct {
	maxConcurrent                                            int
	bin, workDirBase, sharedDir, obsAddr, obsToken, statsDir string
	obsChat, resync                                          bool
	idleTimeout                                              time.Duration
	channels                                                 []channelConfig
	externalSources                                          map[string]external.Source
	legacyBotID                                              string
	configPath                                               string
	fileHash                                                 [32]byte
	fileExists, botFlags                                     bool
}

type fileConfig struct {
	Channels    []channelConfig `json:"channels"`
	LegacyBotID string          `json:"legacy_bot_id"`
	Dashboard   struct {
		Listen      string `json:"listen"`
		Token       string `json:"token"`
		AllowWrites bool   `json:"allow_writes"`
	} `json:"dashboard"`
	Runtime struct {
		Binary        *string `json:"binary"`
		WorkDir       *string `json:"workdir"`
		SharedDir     *string `json:"shared_workdir"`
		StatsDir      *string `json:"stats_dir"`
		IdleTimeout   string  `json:"idle_timeout"`
		MaxConcurrent *int    `json:"max_concurrent_executions"`
	} `json:"runtime"`
}

func loadConfig() (config, error) { return parseConfig(os.Args[1:], os.Stderr) }

func parseConfig(args []string, output io.Writer) (config, error) {
	var cfg config
	var path, botID, secret, names string
	flags := flag.NewFlagSet("nekodispatch", flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&path, "config", "", "本地 JSON 配置文件（默认数据目录下的 config.json）")
	flags.StringVar(&botID, "bot-id", "", "企业微信机器人 BotID")
	flags.StringVar(&secret, "secret", "", "企业微信机器人 Secret")
	flags.StringVar(&names, "bot-names", "", "机器人显示名称及别名，逗号分隔")
	flags.StringVar(&cfg.bin, "bin", "", "NekoCode 可执行文件")
	flags.StringVar(&cfg.workDirBase, "workdir", "", "每个聊天的工作目录的父目录")
	flags.StringVar(&cfg.sharedDir, "shared-workdir", "", "共享工作区")
	flags.StringVar(&cfg.obsAddr, "obs-addr", "", "面板监听地址，空值关闭")
	flags.StringVar(&cfg.obsToken, "obs-token", "", "面板访问 Token")
	flags.BoolVar(&cfg.obsChat, "obs-chat", false, "允许管理任务和对话")
	flags.StringVar(&cfg.statsDir, "stats-dir", "", "观测统计库目录")
	flags.BoolVar(&cfg.resync, "resync", false, "启动时全量重建历史")
	flags.DurationVar(&cfg.idleTimeout, "idle-timeout", 0, "空闲子进程回收间隔")
	if err := flags.Parse(args); err != nil {
		return cfg, err
	}
	if flags.NArg() != 0 {
		return cfg, errors.New("启动参数包含未识别的位置参数")
	}
	overrides := map[string]string{}
	flags.Visit(func(f *flag.Flag) { overrides[f.Name] = f.Value.String() })
	if _, specified := overrides["config"]; !specified {
		path = platform.Env("CONFIG")
	} else if path == "" {
		return cfg, errors.New("-config 需要文件路径")
	}
	explicitPath := path != ""
	if !explicitPath {
		path = filepath.Join(dataDir(), "config.json")
	}

	var f fileConfig
	f.Dashboard.Listen = platform.Env("OBS_ADDR")
	if f.Dashboard.Listen == "" {
		f.Dashboard.Listen = "127.0.0.1:8766"
	}
	f.Dashboard.Token = platform.Env("OBS_TOKEN")
	f.Dashboard.AllowWrites = strings.EqualFold(platform.Env("OBS_CHAT"), "true")
	cfg.configPath = path
	raw, err := os.ReadFile(path)
	hasFile := err == nil
	if hasFile {
		cfg.fileExists = true
		cfg.fileHash = sha256.Sum256(raw)
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		// Decode into a pointer so a top-level null cannot silently turn off channels.
		ptr := &f
		if err := decoder.Decode(&ptr); err != nil {
			return cfg, fmt.Errorf("读取 %s: %w", path, err)
		}
		if ptr == nil || decoder.Decode(new(any)) != io.EOF {
			return cfg, fmt.Errorf("%s 需要单个 JSON 对象", path)
		}
		for _, key := range []string{"bot-id", "secret", "bot-names"} {
			if _, ok := overrides[key]; ok {
				return cfg, fmt.Errorf("已加载 %s，请在 channels 中设置机器人，移除 -%s", path, key)
			}
		}
	} else if explicitPath || !errors.Is(err, os.ErrNotExist) {
		return cfg, fmt.Errorf("打开配置文件: %w", err)
	}
	cfg.maxConcurrent = execution.DefaultConcurrency
	if limit := f.Runtime.MaxConcurrent; limit != nil {
		if *limit < 1 || *limit > 64 {
			return cfg, errors.New("runtime.max_concurrent_executions 需要 1 至 64 的整数")
		}
		cfg.maxConcurrent = *limit
	}
	cfg.externalSources = make(map[string]external.Source)
	cfg.legacyBotID = strings.TrimSpace(f.LegacyBotID)
	cfg.obsAddr, cfg.obsToken, cfg.obsChat = f.Dashboard.Listen, f.Dashboard.Token, f.Dashboard.AllowWrites
	// A file-relative workspace stays stable when the daemon is launched from another directory.
	directory, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return cfg, err
	}
	filePath := func(value *string, env string, command bool) string {
		if value == nil {
			if platformKey, ok := strings.CutPrefix(env, "WECOM_"); ok {
				return platform.Env(platformKey)
			}
			return os.Getenv(env)
		}
		v := *value
		if v == "" || filepath.IsAbs(v) || (command && filepath.Base(v) == v) {
			return v
		}
		return filepath.Join(directory, v)
	}
	cfg.bin = filePath(f.Runtime.Binary, "NEKOCODE_BIN", true)
	cfg.workDirBase = filePath(f.Runtime.WorkDir, "WECOM_WORKDIR", false)
	cfg.sharedDir = filePath(f.Runtime.SharedDir, "WECOM_SHARED_WORKDIR", false)
	cfg.statsDir = filePath(f.Runtime.StatsDir, "WECOM_STATS_DIR", false)
	if f.Runtime.IdleTimeout != "" {
		cfg.idleTimeout, err = time.ParseDuration(f.Runtime.IdleTimeout)
		if err != nil {
			return cfg, errors.New("runtime.idle_timeout 需要时长，例如 10m")
		}
	}
	botID, secret, names = os.Getenv("WECOM_BOT_ID"), os.Getenv("WECOM_BOT_SECRET"), os.Getenv("WECOM_BOT_NAMES")
	for key, value := range overrides {
		if err := flags.Set(key, value); err != nil {
			return cfg, err
		}
	}
	if !hasFile && (botID != "" || secret != "") {
		f.Channels = []channelConfig{{Type: "wecom", BotID: botID, Secret: secret, Names: strings.FieldsFunc(names, func(r rune) bool { return r == ',' || r == '，' })}}
	}
	for _, k := range []string{"bot-id", "secret", "bot-names"} {
		if _, ok := overrides[k]; ok {
			cfg.botFlags = true
		}
	}
	cfg.obsToken = strings.TrimSpace(cfg.obsToken)
	ids := map[string]bool{}
	localDashboard := obs.IsLoopbackListener(cfg.obsAddr)
	tokens := map[string]bool{cfg.obsToken: true}
	haveA2A := false
	for i, ch := range f.Channels {
		if ch.Type != "a2a" && ch.PublicURL != "" {
			return cfg, errors.New("public_url 仅用于 A2A 渠道")
		}
		if ch.Type == "external" || ch.Type == "webhook" || ch.Type == "a2a" {
			if ch.Type == "webhook" {
				ch.Source.Webhook = true
				if err := ch.Source.ValidateWebhook(); err != nil {
					return cfg, err
				}
			} else if ch.Type == "a2a" {
				if haveA2A || ch.PublicURL == "" || ch.EventType != "" || ch.Rules != nil || ch.Instruction != "" || ch.CallbackURL != "" || ch.CallbackToken != "" {
					return cfg, errors.New("请配置一个 A2A 渠道及其 public_url；A2A 不接受 Webhook 规则或回调")
				}
				haveA2A = true
			} else if ch.WorkspaceID != "" || ch.Rules != nil || ch.EventType != "" || ch.Instruction != "" || ch.DefinitionID != "" {
				return cfg, errors.New("external 不接受 Webhook 激活规则")
			}
			if err := ch.Source.Validate(); err != nil {
				return cfg, fmt.Errorf("channels[%d]: %w", i, err)
			}
			if _, ok := cfg.externalSources[ch.ID]; ok || tokens[ch.Token] {
				return cfg, fmt.Errorf("channels[%d] 的来源 ID 或凭证重复", i)
			}
			if !localDashboard && (cfg.obsAddr == "" || cfg.obsToken == "") {
				return cfg, errors.New("external 需要本机面板监听或带 dashboard.token 的 HTTP 监听")
			}
			if ch.BotID != "" || ch.Secret != "" || len(ch.Names) > 0 || ch.MessageScope != "" {
				return cfg, fmt.Errorf("channels[%d] 包含企微专用字段", i)
			}
			if ch.Workspace == "" {
				ch.Workspace = filepath.Join(dataDir(), "external", ch.ID)
			} else if !filepath.IsAbs(ch.Workspace) {
				ch.Workspace = filepath.Join(directory, ch.Workspace)
			}
			tokens[ch.Token] = true
			cfg.externalSources[ch.ID] = ch.Source
			continue
		}
		ch.BotID = strings.TrimSpace(ch.BotID)
		for j, name := range ch.Names {
			ch.Names[j] = strings.TrimSpace(name)
		}
		if ch.Type != "wecom" {
			return cfg, fmt.Errorf("channels[%d].type 仅支持 wecom、webhook、external 或 a2a", i)
		}
		if ch.BotID == "" || strings.TrimSpace(ch.Secret) == "" {
			return cfg, fmt.Errorf("channels[%d] 需要 bot_id 和 secret", i)
		}
		if !validMessageScope(ch.MessageScope) {
			return cfg, fmt.Errorf("channels[%d].message_scope 需要 both、group、single 或 none", i)
		}
		if ids[ch.BotID] {
			return cfg, fmt.Errorf("channels[%d] 的 bot_id 重复", i)
		}
		if ch.Rules != nil || ch.EventType != "" || ch.Instruction != "" || ch.ID != "" || ch.Token != "" || ch.CallbackURL != "" || ch.CallbackToken != "" || ch.Workspace != "" || ch.ApproveTools != nil {
			return cfg, fmt.Errorf("channels[%d] 包含 external 专用字段", i)
		}
		ids[ch.BotID] = true
		cfg.channels = append(cfg.channels, ch)
	}
	if cfg.obsChat && !localDashboard && cfg.obsToken == "" {
		return cfg, errors.New("非本机监听开启后台写入需要 dashboard.token 或 NEKODISPATCH_OBS_TOKEN")
	}
	if !cfg.hasEnabledBot() && cfg.obsAddr == "" {
		return cfg, errors.New("没有可启动的渠道或管理后台")
	}
	return cfg, nil
}

func (cfg config) hasEnabledBot() bool {
	for _, ch := range cfg.channels {
		if !ch.Disabled {
			return true
		}
	}
	return false
}
