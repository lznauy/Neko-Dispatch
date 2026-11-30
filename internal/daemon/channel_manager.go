package daemon

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"nekodispatch/cards"
	"nekodispatch/external"
	"nekodispatch/obs"
	"nekodispatch/router"
	"nekodispatch/wecom"
)

type botConnection struct {
	routing        atomic.Pointer[channelConfig]
	groupNameIssue atomic.Value // string; independent of the socket connection status
	config         channelConfig
	client         *wecom.Client
	cancel         context.CancelFunc
	done           chan struct{}
}

// The manager owns the socket lifetimes. A client stays attached to its bot ID
// across reconnects so existing sessions can still deliver subsequent replies.
type channelManager struct {
	chatLookup func(string, string) wecom.ChatLookup
	external   *external.Service
	mu         sync.Mutex
	ctx        context.Context
	cfg        config
	bots       map[string]*botConnection
	rt         *router.Router
	registry   *cards.Registry
	conn       *obs.Conn
}

func newChannelManager(ctx context.Context, cfg config, rt *router.Router, reg *cards.Registry, conn *obs.Conn, clients map[string]*wecom.Client, chatLookup func(string, string) wecom.ChatLookup) *channelManager {
	m := &channelManager{chatLookup: chatLookup, ctx: ctx, cfg: cfg, rt: rt, registry: reg, conn: conn, bots: map[string]*botConnection{}}
	for _, ch := range cfg.channels {
		b := &botConnection{config: ch, client: clients[ch.BotID]}
		m.bots[ch.BotID] = b
		m.start(b)
	}
	return m
}

func (m *channelManager) start(b *botConnection) {
	ch := b.config
	b.routing.Store(&ch)
	b.groupNameIssue.Store("")
	m.conn.EnableBot(ch.BotID, !ch.Disabled)
	if ch.Disabled {
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	b.cancel = cancel
	b.done = make(chan struct{})
	go func() {
		defer close(b.done)
		wake := make(chan struct{}, 1)
		var worker sync.WaitGroup
		worker.Go(func() {
			syncWeComChatNames(ctx, m.registry, ch.BotID, m.chatLookup(ch.BotID, ch.Secret), wake, func(issue string) { b.groupNameIssue.Store(issue) })
		})
		serveWeCom(ctx, m.ctx, ch, b.client, m.rt, m.conn, wake, m.registry, b.routing.Load)
		cancel()
		worker.Wait()
	}()
}
func (b *botConnection) stop() {
	if b.cancel != nil {
		b.cancel()
		<-b.done
		b.cancel = nil
	}
}
func (m *channelManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.bots {
		b.stop()
	}
}

// A rule edit also saves the shared workspace. Check both against the editor's snapshot.
func webhookRuleVersion(src external.Source) string {
	raw, _ := json.Marshal(struct {
		Workspace string
		Rules     []external.HookRule
	}{src.WorkspaceID, src.HookRules()})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (m *channelManager) Channels() []obs.ChannelInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []obs.ChannelInfo{}
	for id, b := range m.bots {
		status := "disabled"
		if !b.config.Disabled {
			status = m.conn.BotStatus(id)
		}
		scope := b.config.MessageScope
		if scope == "" {
			scope = "both"
		}
		out = append(out, obs.ChannelInfo{Type: "wecom", ID: id, WorkspaceID: b.config.WorkspaceID, MessageScope: scope, GroupNameIssue: b.groupNameIssue.Load().(string), DefinitionID: b.config.DefinitionID, Names: b.config.Names, Enabled: !b.config.Disabled, Status: status})
	}
	for id, src := range m.cfg.externalSources {
		kind := src.Kind()
		status := "available"
		if src.Disabled {
			status = "disabled"
		}
		version := ""
		if kind == "webhook" {
			version = webhookRuleVersion(src)
		}
		out = append(out, obs.ChannelInfo{Type: kind, ID: id, PublicURL: src.PublicURL, RuleVersion: version, WorkspaceID: src.WorkspaceID, Enabled: !src.Disabled, Status: status, EventType: src.EventType, Instruction: src.Instruction, DefinitionID: src.DefinitionID, Rules: src.Rules})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].ID < out[j].ID
	})
	return out
}
func (m *channelManager) SaveChannel(ctx context.Context, in obs.ChannelInput, create bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ctx.Err(); err != nil {
		return err
	}
	if m.cfg.botFlags {
		return errors.New("企微由启动参数管理，请先迁移到 JSON 配置")
	}
	if in.Section != "connection" && in.WorkspaceID != nil && *in.WorkspaceID != "" {
		if _, err := m.registry.SourceWorkspace(ctx, *in.WorkspaceID); err != nil {
			return errors.Join(obs.ErrChannelInput, err)
		}
	}
	if in.Type == "webhook" {
		if in.MessageScope != "" {
			return errors.Join(obs.ErrChannelInput, errors.New("消息触发条件仅适用于企业微信"))
		}
		return m.saveWebhook(ctx, in, create)
	}
	b, exists := m.bots[in.ID]
	if create == exists {
		return obs.ErrChannelConflict
	}
	ch := channelConfig{Type: "wecom", BotID: in.ID, Secret: in.Secret, Source: external.Source{Disabled: !in.Enabled}}
	switch in.Section {
	case "connection":
		if exists {
			ch.MessageScope, ch.WorkspaceID, ch.DefinitionID = b.config.MessageScope, b.config.WorkspaceID, b.config.DefinitionID
		} else {
			ch.MessageScope = "none"
		}
		in.MessageScope = ch.MessageScope
		in.WorkspaceID = nil
		in.DefinitionID = ch.DefinitionID
	case "rules":
		if !exists {
			return obs.ErrChannelConflict
		}
		ch = b.config
		in.Names = b.config.Names
		in.Secret = b.config.Secret
	}
	if !validMessageScope(in.MessageScope) {
		return errors.Join(obs.ErrChannelInput, errors.New("请选择有效的企微消息触发条件"))
	}
	ch.MessageScope = in.MessageScope
	if exists && in.MessageScope == "" {
		ch.MessageScope = b.config.MessageScope
	}
	if in.WorkspaceID != nil {
		ch.WorkspaceID = *in.WorkspaceID
	} else if exists {
		ch.WorkspaceID = b.config.WorkspaceID
	}
	ch.DefinitionID = in.DefinitionID
	if exists && !in.SetTemplate && in.DefinitionID == "" {
		ch.DefinitionID = b.config.DefinitionID
	}
	if err := m.checkTemplate(ctx, ch.DefinitionID); err != nil {
		return err
	}
	if exists && ch.Secret == "" {
		ch.Secret = b.config.Secret
	}
	ch.Names = nil
	for _, s := range in.Names {
		if name := strings.TrimSpace(s); name != "" {
			ch.Names = append(ch.Names, name)
		}
	}
	if err := m.persist(ctx, ch, create); err != nil {
		return err
	}
	if exists && b.config.Secret == ch.Secret && b.config.Disabled == ch.Disabled {
		b.config = ch
		b.routing.Store(&ch)
		return nil
	}
	if exists {
		b.stop()
		b.client.SetSecret(ch.Secret)
	} else {
		b = &botConnection{client: wecom.New(ch.BotID, ch.Secret)}
		m.bots[ch.BotID] = b
		m.rt.RegisterWeCom(ch.BotID, b.client)
	}
	b.config = ch
	m.start(b)
	return nil
}

func (m *channelManager) saveWebhook(ctx context.Context, in obs.ChannelInput, create bool) error {
	if m.external == nil {
		return errors.New("HTTP 事件服务未启动")
	}
	src, exists := m.cfg.externalSources[in.ID]
	if create == exists || (exists && !src.IsWebhook()) {
		return obs.ErrChannelConflict
	}
	if !exists {
		src = external.Source{ID: in.ID, Workspace: filepath.Join(dataDir(), "external", in.ID)}
	}
	src.Webhook = true
	if in.Section == "connection" {
		in.WorkspaceID = nil
		in.Rules = src.Rules
		in.EventType = src.EventType
		in.Instruction = src.Instruction
		in.DefinitionID = src.DefinitionID
	} else if in.Section == "rules" {
		if !exists || in.RuleVersion != webhookRuleVersion(src) {
			return obs.ErrChannelConflict
		}
		in.Secret = ""
		in.Enabled = !src.Disabled
	}
	if in.Secret != "" {
		src.Token = in.Secret
	}
	if in.WorkspaceID != nil {
		src.WorkspaceID = *in.WorkspaceID
	}
	src.Disabled = !in.Enabled
	src.EventType = strings.TrimSpace(in.EventType)
	src.Instruction = strings.TrimSpace(in.Instruction)
	src.DefinitionID = in.DefinitionID
	// A legacy editor only knows one rule and cannot replace a multi-rule connection.
	if in.Rules == nil && (len(src.Rules) > 1 || (len(src.Rules) == 1 && src.Rules[0].Conversation == "new")) {
		return obs.ErrChannelConflict
	}
	src.Rules = in.Rules
	if err := src.ValidateWebhook(); err != nil {
		return errors.Join(obs.ErrChannelInput, err)
	}
	for _, rule := range src.HookRules() {
		if err := m.checkTemplate(ctx, rule.DefinitionID); err != nil {
			return err
		}
	}
	if src.Token == m.cfg.obsToken {
		return errors.New("请使用独立的来源凭证")
	}
	for id, other := range m.cfg.externalSources {
		if id != src.ID && other.Token == src.Token {
			return errors.New("该凭证已用于其他来源")
		}
	}
	if err := m.persist(ctx, channelConfig{Type: "webhook", Source: src}, create); err != nil {
		return err
	}
	m.rt.RegisterExternalPolicy(src.ID, router.ExternalPolicy{Workspace: src.Workspace, ApproveTools: src.ApproveTools})
	m.external.Configure(src)
	m.cfg.externalSources[src.ID] = src
	return nil
}

func (m *channelManager) SetChannelEnabled(ctx context.Context, kind, id string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cfg.botFlags {
		return obs.ErrChannelConflict
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	var ch channelConfig
	b := m.bots[id]
	if kind == "wecom" {
		if b == nil {
			return sql.ErrNoRows
		}
		ch = b.config
	} else {
		src, ok := m.cfg.externalSources[id]
		if !ok || kind != src.Kind() {
			return sql.ErrNoRows
		}
		if m.external == nil {
			return errors.New("HTTP 事件服务未启动")
		}
		ch = channelConfig{Type: kind, Source: src}
	}
	changed := ch.Disabled == enabled
	ch.Disabled = !enabled
	if err := m.writeConfig(ctx, ch, false, true); err != nil {
		return err
	}
	if !changed {
		return nil
	}
	if kind == "wecom" {
		b.stop()
		b.config = ch
		m.start(b)
	} else {
		m.external.Configure(ch.Source)
		m.cfg.externalSources[id] = ch.Source
	}
	return nil
}

func (m *channelManager) checkTemplate(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	_, err := m.registry.Definition(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.Join(obs.ErrChannelInput, errors.New("任务模板不存在"))
	}
	return err
}

// Replace only the requested channel in the original JSON. Reject stale files
// rather than overwriting an operator's independent edits.
func (m *channelManager) persist(ctx context.Context, ch channelConfig, create bool) error {
	return m.writeConfig(ctx, ch, create, false)
}

func (m *channelManager) writeConfig(ctx context.Context, ch channelConfig, create, switchOnly bool) error {
	path := m.cfg.configPath
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if (err == nil) != m.cfg.fileExists || (err == nil && sha256.Sum256(raw) != m.cfg.fileHash) {
		return errors.Join(obs.ErrChannelConflict, errors.New("配置文件已从外部修改，请重启服务重新载入"))
	}
	doc := map[string]json.RawMessage{}
	var entries []json.RawMessage
	if m.cfg.fileExists {
		if err = json.Unmarshal(raw, &doc); err != nil {
			return err
		}
		if list := doc["channels"]; list != nil {
			if err = json.Unmarshal(list, &entries); err != nil {
				return err
			}
		}
	} else {
		for _, prior := range m.cfg.channels {
			record, err := json.Marshal(prior)
			if err != nil {
				return err
			}
			entries = append(entries, record)
		}
	}
	record, err := json.Marshal(ch)
	if err != nil {
		return err
	}
	if create {
		entries = append(entries, record)
	} else {
		found := false
		for i, entry := range entries {
			var prev channelConfig
			if err = json.Unmarshal(entry, &prev); err != nil {
				return err
			}
			if prev.Type == ch.Type && ((ch.Type == "wecom" && strings.TrimSpace(prev.BotID) == ch.BotID) || (ch.Type != "wecom" && prev.ID == ch.ID)) {
				if switchOnly {
					if prev.Disabled == ch.Disabled && m.cfg.fileExists {
						return nil
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(entry, &fields); err != nil {
						return err
					}
					fields["disabled"], _ = json.Marshal(ch.Disabled)
					record, err = json.Marshal(fields)
					if err != nil {
						return err
					}
				}
				entries[i] = record
				found = true
				break
			}
		}
		if !found {
			return obs.ErrChannelConflict
		}
	}
	doc["channels"], err = json.Marshal(entries)
	if err != nil {
		return err
	}
	output, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	output = append(output, '\n')
	if m.cfg.fileExists {
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := replaceChannelConfig(path, output); err != nil {
		return err
	}
	if ch.Type == "wecom" && create && len(m.bots) == 0 {
		if err := m.registry.BindLegacy(ctx, m.cfg.legacyBotID, []string{ch.BotID}); err != nil {
			if m.cfg.fileExists {
				return errors.Join(err, replaceChannelConfig(path, raw))
			}
			return errors.Join(err, os.Remove(path))
		}
	}
	m.cfg.fileHash = sha256.Sum256(output)
	m.cfg.fileExists = true
	return nil
}

func replaceChannelConfig(path string, output []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".channels-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(output); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
