package cards

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
)

const routePrefix = "wecom~"

// New routes encode both identities into one URL/path-safe component. Existing
// raw routes remain attached to their original bot and keep their workdirs.
func (r *Registry) WeComKey(botID, target string) string {
	if botID == r.legacyBotID.Load().(string) && !strings.HasPrefix(target, routePrefix) && fs.ValidPath(target) && target != "." && !strings.ContainsAny(target, `/\`) {
		return target
	}
	enc := base64.RawURLEncoding.EncodeToString
	return routePrefix + enc([]byte(botID)) + "~" + enc([]byte(target))
}

func splitRoute(key string) (bot, target string, ok bool) {
	s, ok := strings.CutPrefix(key, routePrefix)
	if !ok {
		return "", "", false
	}
	a, b, ok := strings.Cut(s, "~")
	if !ok {
		return "", "", false
	}
	id, err := base64.RawURLEncoding.DecodeString(a)
	chat, chatErr := base64.RawURLEncoding.DecodeString(b)
	if err != nil || chatErr != nil || len(id) == 0 || len(chat) == 0 {
		return "", "", false
	}
	return string(id), string(chat), true
}

func (r *Registry) identify(c Card) Card {
	if c.Source == WeCom {
		id, target, ok := splitRoute(c.Key)
		if !ok {
			id, target = r.legacyBotID.Load().(string), c.Key
		}
		c.BotID, c.Target = id, target
		defaultTitle := c.Title == c.Key
		if defaultTitle {
			c.Title = target
		}
		var nameKey, idKey, pending string
		switch c.ChatType {
		case "group":
			nameKey, idKey, pending = "wecomGroupName", "wecomChatId", "群名待同步"
		case "single":
			nameKey, idKey, pending = "wecomSenderName", "wecomSenderId", "私聊 · "+target
		default:
			return c
		}
		if c.SourceTags == nil {
			c.SourceTags = make(map[string]string)
		}
		c.SourceTags[idKey] = target
		if defaultTitle {
			c.Title = c.SourceTags[nameKey]
			if c.Title == "" {
				c.Title = pending
			}
		}
	}
	return c
}

// BindLegacy assigns historical cards before starting their first connector.
func (r *Registry) BindLegacy(ctx context.Context, explicit string, ids []string) error {
	r.legacyMu.Lock()
	defer r.legacyMu.Unlock()
	if saved := r.legacyBotID.Load().(string); saved != "" {
		if explicit != "" && explicit != saved {
			return errors.New("legacy_bot_id 与已保存的旧会话归属冲突")
		}
		return nil
	}
	owner := explicit
	if owner == "" {
		if len(ids) == 0 {
			return nil
		}
		var legacy bool
		err := r.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM cards WHERE source=? AND route NOT GLOB ?)", WeCom, routePrefix+"*").Scan(&legacy)
		if err != nil || !legacy {
			return err
		}
		if len(ids) != 1 {
			return errors.New("旧企微会话缺少机器人标识，请在配置文件用 legacy_bot_id 指定原机器人的 bot_id")
		}
		owner = ids[0]
	}
	if _, err := r.db.ExecContext(ctx, "INSERT INTO legacy_owner(singleton,bot_id) VALUES(1,?)", owner); err != nil {
		return err
	}
	r.legacyBotID.Store(owner)
	return nil
}

func (r *Registry) ObserveChatType(ctx context.Context, c Card, chatType string) error {
	if c.ChatType == chatType || (chatType != "group" && chatType != "single") {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE cards SET chat_type=?, source_tags=json_remove(source_tags,
		CASE WHEN ?='single' THEN '$.wecomGroupName' ELSE '$.wecomSenderName' END)
		WHERE id=? AND source=? AND deleting=0`, chatType, chatType, c.ID, WeCom)
	return err
}

// WeComChatCards snapshots the destination and task ID for this specific bot.
func (r *Registry) WeComChatCards(ctx context.Context, botID string) ([]Card, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT id,route,chat_type,source_tags FROM cards WHERE source=? AND chat_type IN ('group','single') AND deleting=0", WeCom)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chats []Card
	for rows.Next() {
		card := Card{Source: WeCom}
		var tags string
		if err := rows.Scan(&card.ID, &card.Key, &card.ChatType, &tags); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(tags), &card.SourceTags); err != nil {
			return nil, err
		}
		card = r.identify(card)
		if card.BotID == botID {
			chats = append(chats, card)
		}
	}
	return chats, rows.Err()
}

// Both guards discard results for tasks that were deleted or changed chat type during lookup.
func (r *Registry) SetWeComChatName(ctx context.Context, cardID, chatType, name string) error {
	name = strings.TrimSpace(name)
	var path string
	switch chatType {
	case "group":
		path = "$.wecomGroupName"
	case "single":
		path = "$.wecomSenderName"
	default:
		return errors.New("无法识别的企微聊天类型")
	}
	if name == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE cards SET source_tags=json_set(source_tags,?,?)
		WHERE id=? AND source=? AND chat_type=? AND deleting=0 AND json_extract(source_tags,?) IS NOT ?`,
		path, name, cardID, WeCom, chatType, path, name)
	return err
}
