package app_test

import (
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/app"
)

func TestNextScheduleTime(t *testing.T) {
	base := time.Date(2026, 12, 8, 10, 12, 30, 0, time.UTC)

	tests := []struct {
		spec string
		want time.Time
	}{
		{"@every 5m", time.Date(2026, 12, 8, 10, 17, 30, 0, time.UTC)},
		{"@hourly", time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)},
		{"@daily", time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)},
		{"*/15 * * * *", time.Date(2026, 12, 8, 10, 15, 0, 0, time.UTC)},
		{"30 14 * * *", time.Date(2026, 12, 8, 14, 30, 0, 0, time.UTC)},
		// 2026-12-08 is Tuesday (2); 5-7 = Fri/Sat/Sun -> next is Fri 2026-12-11 09:00
		{"0 9 * * 5-7", time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)},
	}
	for _, tc := range tests {
		got, err := app.NextScheduleTime(tc.spec, base)
		if err != nil {
			t.Errorf("NextScheduleTime(%q): unexpected error: %v", tc.spec, err)
			continue
		}
		if !got.Equal(tc.want) {
			t.Errorf("NextScheduleTime(%q) = %s, want %s", tc.spec, got.Format(time.RFC3339), tc.want.Format(time.RFC3339))
		}
	}

	invalid := []string{"", "@every 2s", "@every bogus", "* * *", "60 * * * *", "* 25 * * *", "0 9 * * 9-1"}
	for _, spec := range invalid {
		if err := app.ValidateSchedule(spec); err == nil {
			t.Errorf("expected ValidateSchedule(%q) error, got nil", spec)
		}
	}
}
