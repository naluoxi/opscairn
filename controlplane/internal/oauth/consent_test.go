package oauth

import (
	"testing"
	"time"
)

func TestGrantCalendarYear(t *testing.T) {
	for _, pair := range [][2]string{
		{"2028-02-29T09:23:11Z", "2029-02-28T09:23:11Z"},
		{"2027-09-30T11:00:00Z", "2028-09-30T11:00:00Z"},
		{"2027-12-01T01:00:00+08:00", "2028-11-30T17:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, pair[0])
		if err != nil || maxGrantExpiry(now).Format(time.RFC3339) != pair[1] {
			t.Errorf("unexpected maximum expiry for %s", pair[0])
		}
	}
}
