package daemon

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFileConfigAndLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WECOM_CONFIG", "")
	t.Setenv("WECOM_DATA_DIR", dir)
	t.Setenv("WECOM_BOT_ID", "legacy")
	t.Setenv("WECOM_BOT_SECRET", "old-secret")
	t.Setenv("WECOM_OBS_TOKEN", "unused")
	t.Setenv("WECOM_OBS_ADDR", "127.0.0.1:1111")
	cfg, err := parseConfig([]string{"-bot-id", "override"}, io.Discard)
	if err != nil || len(cfg.channels) != 1 || cfg.channels[0].BotID != "override" {
		t.Fatal("single-bot fallback failed", err)
	}
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"dashboard":{"listen":"127.0.0.1:2222","token":" file-token ","allow_writes":true},"runtime":{"workdir":"work","binary":"nekocode-headless"},"channels":[{"type":"wecom","bot_id":"a","secret":"first"},{"type":"wecom","bot_id":"b","secret":"second"}]}`)
	t.Chdir(t.TempDir())
	cfg, err = parseConfig([]string{"-obs-chat=false"}, io.Discard)
	if err != nil || len(cfg.channels) != 2 || cfg.channels[0].BotID != "a" || cfg.channels[1].BotID != "b" || cfg.obsChat || cfg.obsToken != "file-token" || cfg.obsAddr != "127.0.0.1:2222" || cfg.workDirBase != filepath.Join(dir, "work") || cfg.bin != "nekocode-headless" {
		t.Fatal("file configuration or explicit override failed", err)
	}
	write(`{"channels":[]}`)
	cfg, err = parseConfig(nil, io.Discard)
	if err != nil || len(cfg.channels) != 0 {
		t.Fatal("empty channels fell back to environment", err)
	}
	for _, bad := range []string{`{"channels":[{"type":"wecom","bot_id":"a"}]}`, `{"channels":[{"type":"qq","bot_id":"a","secret":"a"}]}`, `{"channels":[{"type":"wecom","bot_id":"a","secret":"one"},{"type":"wecom","bot_id":"a","secret":"two"}]}`, `{"chanels":[]}`, `{"dashboard":{"listen":""}}`, `null`, `{}{}`, `{`} {
		write(bad)
		if _, err := parseConfig(nil, io.Discard); err == nil {
			t.Error("accepted invalid config:", bad)
		}
	}
	if _, err := parseConfig([]string{"-config", filepath.Join(dir, "missing")}, io.Discard); err == nil {
		t.Fatal("explicitly missing file fell back")
	}
}

func TestExternalChannelConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("WECOM_DATA_DIR", dir)
	t.Setenv("WECOM_CONFIG", "")
	write := func(channels string) (config, error) {
		t.Helper()
		body := `{"dashboard":{"token":"admin","listen":"127.0.0.1:8766"},"channels":[` + channels + `]}`
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return parseConfig(nil, io.Discard)
	}
	const src = `{"type":"external","id":"desk","token":"events","workspace":"desk-files"}`
	cfg, err := write(src + `,{"type":"wecom","bot_id":"bot","secret":"im-secret"}`)
	if err != nil || len(cfg.channels) != 1 || cfg.externalSources["desk"].Workspace != filepath.Join(dir, "desk-files") {
		t.Fatal("mixed source config", err)
	}
	for _, channels := range []string{src + "," + src, src + `,{"type":"external","id":"another","token":"events"}`, `{"type":"external","id":"desk","token":"admin"}`, `{"type":"external","id":"desk","token":"events","callback_token":"oops"}`, `{"type":"external","id":"desk","token":"events","callback_url":"file:///tmp/data"}`} {
		if _, err := write(channels); err == nil {
			t.Error("accepted invalid source config")
		}
	}
}

func TestTokenOptionalForLoopbackWrites(t *testing.T) {
	t.Setenv("WECOM_DATA_DIR", t.TempDir())
	t.Setenv("WECOM_CONFIG", "")
	for _, tc := range []struct {
		addr, token string
		ok          bool
	}{
		{"127.0.0.1:8766", "", true}, {"[::1]:8766", "", true},
		{"localhost:8766", "", true}, {":8766", "", false},
		{"0.0.0.0:8766", "", false}, {"0.0.0.0:8766", "configured", true},
	} {
		_, err := parseConfig([]string{"-obs-addr", tc.addr, "-obs-token", tc.token, "-obs-chat=true"}, io.Discard)
		if (err == nil) != tc.ok {
			t.Errorf("addr=%q configured=%t err=%v", tc.addr, tc.token != "", err)
		}
	}
}

func TestA2AChannelConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	load := func(entries string) (config, error) {
		t.Helper()
		if err := os.WriteFile(path, []byte(`{"dashboard":{"listen":"127.0.0.1:8766","token":"admin"},"channels":[`+entries+`]}`), 0600); err != nil {
			t.Fatal(err)
		}
		return parseConfig([]string{"-config", path}, io.Discard)
	}
	const src = `{"type":"a2a","id":"review","token":"peer","definition_id":"template","public_url":"https://desk.example/a2a"}`
	cfg, err := load(src)
	if err != nil || cfg.externalSources["review"].Instance() != "$a2a/review" || cfg.externalSources["review"].DefinitionID != "template" {
		t.Fatal(err, cfg.externalSources)
	}
	for _, bad := range []string{
		src + "," + src,
		`{"type":"a2a","id":"other","token":"peer"}`,
		`{"type":"external","id":"external","token":"peer","public_url":"https://host/a2a"}`,
		`{"type":"a2a","id":"review","token":"admin","public_url":"https://host/a2a"}`,
		`{"type":"a2a","id":"review","token":"peer","public_url":"file:///tmp/test"}`,
	} {
		if _, err := load(bad); err == nil {
			t.Fatal("accepted invalid A2A configuration", bad)
		}
	}
}
