package session

import (
	"slices"
	"strings"
	"testing"
)

func TestHeadlessEnvironmentKeepsRuntimeSettingsAndDropsDaemonCredentials(t *testing.T) {
	t.Setenv("WECOM_BOT_SECRET", "fixture-bot-secret")
	t.Setenv("WECOM_OBS_TOKEN", "fixture-dashboard-token")
	t.Setenv("NEKODISPATCH_OBS_TOKEN", "fixture-platform-token")
	t.Setenv("NEKOCODE_TEST_SETTING", "fixture-setting")
	cmd := headlessCommand(t.Context(), "unused", t.TempDir())
	if !slices.Contains(cmd.Env, "NEKOCODE_TEST_SETTING=fixture-setting") {
		t.Fatal("worker lost its runtime configuration")
	}
	for _, entry := range cmd.Env {
		name, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, "WECOM_BOT_SECRET") || strings.EqualFold(name, "WECOM_OBS_TOKEN") || strings.EqualFold(name, "NEKODISPATCH_OBS_TOKEN") {
			t.Fatal("worker inherited a daemon credential")
		}
	}
}
