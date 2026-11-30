package obs

import (
	"context"
	"encoding/json"
	"fmt"
	"nekodispatch/cards"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// Each range the dashboard offers must produce slices a person can read: the
// bar count stays bounded while the slice width matches the span.
func TestOverviewBucketsPerRange(t *testing.T) {
	cases := []struct {
		hours int
		want  int
		why   string
	}{
		{3, 36, "3 小时 → 5 分钟一段"},
		{24, 24, "24 小时 → 1 小时一段"},
		{72, 24, "3 天 → 3 小时一段"},
		{168, 28, "7 天 → 6 小时一段"},
		// Ranges the UI does not offer still get a readable slice width.
		{1, 12, "1 小时 → 5 分钟一段"},
		{2, 24, "2 小时 → 5 分钟一段"},
		{48, 16, "48 小时 → 3 小时一段"},
	}
	for _, c := range cases {
		if got := overviewBuckets(time.Duration(c.hours) * time.Hour); got != c.want {
			t.Errorf("overviewBuckets(%d) = %d, want %d (%s)", c.hours, got, c.want, c.why)
		}
	}
}

// The bar count must never exceed what the chart can show legibly.
func TestOverviewBucketsStayBounded(t *testing.T) {
	for hours := 1; hours <= 24*30; hours++ {
		got := overviewBuckets(time.Duration(hours) * time.Hour)
		if got < 1 || got > 48 {
			t.Fatalf("overviewBuckets(%d) = %d, out of range", hours, got)
		}
	}
}

func TestOverviewSelectedWindow(t *testing.T) {
	store, live := newTestStore(t)
	start := time.Date(2026, 1, 2, 12, 34, 0, 0, time.UTC)
	end := start.Add(17*time.Minute + time.Second)
	for i, at := range []time.Time{start.Add(-time.Millisecond), start, end.Add(-time.Millisecond), end} {
		store.EnqueueTurn("chat", sampleTurn(strconv.Itoa(i), at, i == 2))
	}
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler := NewServer(store, live, nil, "", "", nil).Handler()
	get := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/overview?"+query, nil))
		return w
	}
	query := fmt.Sprintf("from=%d&to=%d", start.UnixMilli(), end.UnixMilli())
	w := get(query)
	var ov Overview
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &ov) != nil {
		t.Fatal(w.Body.String())
	}
	if !ov.From.Equal(start) || !ov.To.Equal(end) || ov.Turns != 2 || ov.FailedTurns != 1 || ov.Tokens.Input != 2000 ||
		len(ov.Buckets) != 18 || ov.Buckets[0].Turns != 1 || ov.Buckets[len(ov.Buckets)-1].Failed != 1 {
		t.Fatalf("unexpected interval: %+v", ov)
	}
	for _, bad := range []string{"from=0", "to=1", "from=a&to=b", "from=2&to=2", "from=2&to=1", "from=0&to=2592000001", query + "&hours=24", "from=9999999999998&to=9999999999999"} {
		if w := get(bad); w.Code != 400 {
			t.Errorf("query %s: HTTP %d", bad, w.Code)
		}
	}
}

func TestOverviewPreviousUsageOutsideWindow(t *testing.T) {
	store, _ := newTestStore(t)
	start := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	add := func(id string, offset time.Duration, input, output int) {
		rec := sampleTurn(id, start.Add(offset), false)
		rec.Usage.TurnInput, rec.Usage.TurnOutput = input, output
		rec.Usage.TurnCached, rec.Usage.TurnNew = 0, 0
		store.EnqueueTurn("chat", rec)
	}
	add("older", -2*time.Hour, 60, 30)
	add("previous", -30*time.Minute, 0, 20)
	add("zero", -time.Minute, 0, 0)
	add("current", 0, 0, 0)
	add("later", time.Hour, 100, 50)
	if err := store.flushWait(context.Background()); err != nil {
		t.Fatal(err)
	}
	query := func(from time.Time) Overview {
		t.Helper()
		ov, err := store.Overview(context.Background(), from, from.Add(time.Hour), 12)
		if err != nil {
			t.Fatal(err)
		}
		return ov
	}
	ov := query(start)
	if ov.Turns != 1 || ov.Tokens.Total != 0 || ov.PreviousUsage == nil || ov.PreviousUsage.ID != "previous" || ov.PreviousUsage.Output != 20 || !ov.PreviousUsage.FinishedAt.Equal(start.Add(-30*time.Minute)) {
		t.Fatalf("empty usage window: %+v", ov)
	}
	if got := query(start.Add(-4 * time.Hour)); got.PreviousUsage != nil {
		t.Fatalf("unexpected later usage: %+v", got.PreviousUsage)
	}
	if got := query(start.Add(time.Hour)); got.PreviousUsage != nil || got.Tokens.Total != 150 {
		t.Fatalf("nonempty usage window: %+v", got)
	}
}

func TestOverviewTaskDrilldowns(t *testing.T) {
	store, live := newTestStore(t)
	reg, err := cards.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := t.Context()
	card, err := reg.Create(ctx, "日报")
	if err != nil {
		t.Fatal(err)
	}
	thread, err := reg.NewConversation(ctx, card.Key, card.ID, "周一")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	for i, route := range []string{thread.Key, card.Key, "legacy", "legacy"} {
		rec := sampleTurn(strconv.Itoa(i), start.Add(time.Duration(i)*time.Minute), i != 0)
		rec.DurationMS = int64(1000 * (i + 1))
		store.EnqueueTurn(route, rec)
	}
	if err := store.flushWait(ctx); err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, live, nil, "", "", nil)
	server.SetCards(reg, CardActions{})
	h := server.Handler()
	get := func(path string, dst any) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s (%d): %s", path, w.Code, w.Body.String())
		}
		if err := json.NewDecoder(w.Body).Decode(dst); err != nil {
			t.Fatal(err)
		}
	}
	period := fmt.Sprintf("from=%d&to=%d", start.UnixMilli(), start.Add(3*time.Minute).UnixMilli())
	var ov Overview
	get("/api/overview?"+period, &ov)
	if len(ov.Tasks) != 2 || ov.Tasks[0] != (TaskUsage{Key: card.Key, Title: "日报", Turns: 2, Tokens: 2100}) || ov.Tasks[1].Key != "legacy" || ov.Tasks[1].Tokens != 1050 {
		t.Fatalf("task ownership %+v", ov.Tasks)
	}
	if ov.Slowest == nil || ov.Slowest.ID != "2" || ov.Slowest.DurationMS != 3000 || ov.ToolErrors != 3 || ov.ToolCalls != 9 || ov.P95MS != 2900 || ov.P50MS != 2000 {
		t.Fatalf("slowest / totals: %+v", ov)
	}
	var failures struct {
		Turns []TurnView
		Total int
	}
	get("/api/turns?failed=1&limit=1&offset=1&"+period, &failures)
	if failures.Total != ov.FailedTurns || failures.Total != 2 || len(failures.Turns) != 1 || failures.Turns[0].ID != "1" {
		t.Fatalf("failed turns: %+v", failures)
	}
}
