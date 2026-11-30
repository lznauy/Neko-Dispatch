// WeCom socket callbacks identify the sender and chat. The directory supplies display names.
package wecom

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type ChatRef struct {
	Type string
	ID   string
}

// ChatLookup can return verified names together with an error from another endpoint.
type ChatLookup func(ctx context.Context, unresolvedSenders []string) (map[ChatRef]string, error)

// NewChatLookup is owned by one connection's serial metadata worker.
func NewChatLookup(botID, secret string) ChatLookup {
	d := &chatDirectory{botID: botID, secret: secret, base: "https://qyapi.weixin.qq.com", client: &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return d.names
}

type chatDirectory struct {
	botID, secret, base, token string
	client                     *http.Client
}

const ErrDirectoryUnauthorized = directoryError(850002)

type directoryError int

func (e directoryError) Error() string { return fmt.Sprintf("企微错误码 %d", int(e)) }

type directoryReply struct {
	Code    int    `json:"errcode"`
	Token   string `json:"token"`
	Results string `json:"results_json"`
}

func (d *chatDirectory) post(ctx context.Context, path string, payload any, token string) (directoryReply, error) {
	var reply directoryReply
	data, err := json.Marshal(payload)
	if err != nil {
		return reply, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+path, bytes.NewReader(data))
	if err != nil {
		return reply, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return reply, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reply, fmt.Errorf("企微 HTTP %d", resp.StatusCode)
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return reply, err
	}
	if len(body) > limit || json.Unmarshal(body, &reply) != nil {
		return reply, errors.New("企微目录响应格式异常")
	}
	if reply.Code != 0 {
		return reply, directoryError(reply.Code)
	}
	return reply, nil
}

func (d *chatDirectory) authenticate(ctx context.Context) error {
	now := time.Now().Unix()
	nonce := rand.Text()
	signature := sha256.Sum256([]byte(d.secret + d.botID + strconv.FormatInt(now, 10) + nonce))
	reply, err := d.post(ctx, "/cgi-bin/aibot/cli/get_cli_config", map[string]any{
		"bot_id": d.botID, "time": now, "nonce": nonce, "signature": fmt.Sprintf("%x", signature), "bind_source": 1,
	}, "")
	if err != nil {
		return err
	}
	if reply.Token == "" {
		return errors.New("企微未返回目录凭证")
	}
	d.token = reply.Token
	return nil
}

func (d *chatDirectory) query(ctx context.Context, path string, input any, output any) error {
	payload, err := json.Marshal(input)
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		if d.token == "" {
			if err := d.authenticate(ctx); err != nil {
				return err
			}
		}
		reply, err := d.post(ctx, path, map[string]string{"payload": string(payload)}, d.token)
		if err == nil {
			err = decodeDirectoryResult(reply.Results, output)
		}
		if errors.Is(err, directoryError(853004)) {
			d.token = ""
			if attempt == 0 {
				continue
			}
		}
		if errors.Is(err, ErrDirectoryUnauthorized) {
			d.token = ""
		}
		return err
	}
}

func decodeDirectoryResult(raw string, output any) error {
	var envelope struct {
		Result string `json:"result"`
		Error  *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(raw), &envelope) != nil {
		return errors.New("企微未返回目录查询结果")
	}
	if envelope.Error != nil && envelope.Error.Code != 0 {
		return directoryError(envelope.Error.Code)
	}
	if json.Unmarshal([]byte(envelope.Result), output) != nil {
		return errors.New("企微目录查询结果格式异常")
	}
	return nil
}

func (d *chatDirectory) names(ctx context.Context, unresolvedSenders []string) (map[ChatRef]string, error) {
	var sessions struct {
		Sessions []struct {
			ID   string `json:"chat_id"`
			Type string `json:"chat_type"`
			Name string `json:"chat_name"`
		} `json:"sessions"`
	}
	err := d.query(ctx, "/cli/message/aibot/sessions/list", struct{}{}, &sessions)
	names := make(map[ChatRef]string)
	if err == nil {
		for _, s := range sessions.Sessions {
			name := strings.TrimSpace(s.Name)
			if (s.Type == "group" || s.Type == "single") && s.ID != "" && name != "" {
				names[ChatRef{s.Type, s.ID}] = name
			}
		}
	}
	var missing []string
	for _, id := range unresolvedSenders {
		if names[ChatRef{"single", id}] == "" {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return names, err
	}
	contactErr := d.senderNames(ctx, missing, names)
	return names, errors.Join(err, contactErr)
}

var ErrContactsUnauthorized = errors.New("企微通讯录查询未获授权（850002）")

func (d *chatDirectory) senderNames(ctx context.Context, ids []string, names map[ChatRef]string) error {
	for batch := range slices.Chunk(ids, 10) {
		var result struct {
			Users []struct {
				UserID string `json:"userid"`
				Name   string `json:"name"`
			} `json:"users"`
		}
		err := d.query(ctx, "/cli/contact/users/search", map[string][]string{"keywords": batch}, &result)
		if errors.Is(err, ErrDirectoryUnauthorized) {
			return ErrContactsUnauthorized
		}
		if err != nil {
			return err
		}
		for _, u := range result.Users {
			if name := strings.TrimSpace(u.Name); name != "" && slices.Contains(batch, u.UserID) {
				names[ChatRef{"single", u.UserID}] = name
			}
		}
	}
	return nil
}
