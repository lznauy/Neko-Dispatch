package cards

import "testing"

func TestWebhookReceiptsSurviveRestartAndExpirePerSource(t *testing.T) {
	dir := t.TempDir()
	reg, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	add := func(source string, i int) {
		t.Helper()
		if err := reg.RecordWebhook(ctx, source, WebhookReceipt{At: int64(i), Outcome: "unmatched", Code: 204}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 505; i++ {
		add("one", i)
		if i == 2 {
			add("two", i)
		}
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	reg, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rows, err := reg.RecentWebhooks(ctx, "one")
	if err != nil || len(rows) != 500 || rows[0].At != 505 || rows[499].At != 6 {
		t.Fatal("retained receipts", len(rows), err)
	}
	var stored int
	if err := reg.db.QueryRow("SELECT count(*) FROM webhook_receipts").Scan(&stored); err != nil || stored != 501 {
		t.Fatal("stored receipts", stored, err)
	}
	other, err := reg.RecentWebhooks(ctx, "two")
	if err != nil || len(other) != 1 || other[0].At != 2 {
		t.Fatal(other, err)
	}
}
