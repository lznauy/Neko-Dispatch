package obs

import (
	"context"
	"testing"

	"nekodispatch/session"
)

// 全链路不变量：同一轮对话无论经过 实时写 → 重建重放 多少次，
// turns 表只有一行，聚合不虚高。
func TestInvariant_LiveThenRebuild(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()

	writeRun(t, root, "20261018T100000-111111111", "run_1", []string{
		`{"type":"run_started","run_id":"run_1","time":"2026-10-18T10:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_1","time":"2026-10-18T10:00:05+08:00","usage":{"turnInput":100,"turnOutput":50}}`,
	})
	owners := map[string]string{"20261018T100000-111111111": "chat-a"}

	// 1. 实时路径先写（模拟 result 帧，同 id）
	store.EnqueueTurn("chat-a", sessionTurn("20261018T100000-111111111/run_1", 100, 50))
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// 2. 重建路径随后扫到同一 run（水位=0，会读入）
	if _, err := RebuildTurns(ctx, store, root, owners); err != nil {
		t.Fatal(err)
	}

	// 3. 再来一次增量（水位已推进）
	if _, err := RebuildTurns(ctx, store, root, owners); err != nil {
		t.Fatal(err)
	}

	var rows, turns, tin int
	store.db.QueryRow("SELECT COUNT(*), SUM(in_tokens) FROM turns").Scan(&rows, &tin)
	store.db.QueryRow("SELECT turns FROM sessions WHERE chat_id='chat-a'").Scan(&turns)
	if rows != 1 {
		t.Fatalf("turns 行数 = %d，期望 1（三种写入只留一行）", rows)
	}
	if turns != 1 {
		t.Fatalf("sessions.turns = %d，期望 1", turns)
	}
	if tin != 100 {
		t.Fatalf("in_tokens = %d，期望 100（不得累加）", tin)
	}
}

// 水位落后于实时写入：重启后重建扫描到的 run 已被实时路径写过。
// 跳过条件依赖 stored 集合而非仅水位，这里验证水位推进也正确。
func TestInvariant_WatermarkAfterLiveWrite(t *testing.T) {
	root := t.TempDir()
	store := newStore(t)
	ctx := context.Background()

	writeRun(t, root, "20261018T100000-111111111", "run_9", []string{
		`{"type":"run_started","run_id":"run_9","time":"2026-10-18T11:00:00+08:00"}`,
		`{"type":"run_done","run_id":"run_9","time":"2026-10-18T11:00:05+08:00","usage":{"turnInput":10,"turnOutput":5}}`,
	})
	owners := map[string]string{"20261018T100000-111111111": "chat-a"}

	// 实时先写
	store.EnqueueTurn("chat-a", sessionTurn("20261018T100000-111111111/run_9", 10, 5))
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	// 重建（水位 0 → 会读 run_9，与已有行同 id → REPLACE，聚合不重复计）
	res, err := RebuildTurns(ctx, store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored != 1 {
		t.Fatalf("restored = %d", res.Restored)
	}
	var turns, tin int
	store.db.QueryRow("SELECT turns, tokens_in FROM sessions WHERE chat_id='chat-a'").Scan(&turns, &tin)
	if turns != 1 || tin != 10 {
		t.Fatalf("聚合 = turns %d, in %d，期望 1/10", turns, tin)
	}
	// 水位应推进到 9
	if wm := mustWatermark(t, store); wm != "9" {
		t.Fatalf("水位 = %q，期望 9", wm)
	}

	// 下次启动：水位 9，run_9 已入库 → 扫 0
	res2, err := RebuildTurns(ctx, store, root, owners)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Scanned != 0 {
		t.Fatalf("增量扫描 = %d，期望 0", res2.Scanned)
	}
}

func sessionTurn(id string, in, out int) session.TurnRecord {
	return session.TurnRecord{
		ID: id, SessionID: "20261018T100000-111111111", RunID: "run_" + id[len(id)-1:],
		Usage: session.Usage{TurnInput: in, TurnOutput: out},
	}
}

func mustWatermark(t *testing.T, store *Store) string {
	t.Helper()
	v, ok, err := store.MetaValue(context.Background(), syncWatermarkKey)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return v
}
