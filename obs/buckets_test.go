package obs

import "testing"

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
		if got := overviewBuckets(c.hours); got != c.want {
			t.Errorf("overviewBuckets(%d) = %d, want %d (%s)", c.hours, got, c.want, c.why)
		}
	}
}

// The bar count must never exceed what the chart can show legibly.
func TestOverviewBucketsStayBounded(t *testing.T) {
	for hours := 1; hours <= 24*30; hours++ {
		got := overviewBuckets(hours)
		if got < 1 || got > 48 {
			t.Fatalf("overviewBuckets(%d) = %d, out of range", hours, got)
		}
	}
}
