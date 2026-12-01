package pricing

import (
	"testing"
	"time"
)

func utc(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

// 2026-09-21 is a Monday.
func TestDeepSeekPeakStatus(t *testing.T) {
	cases := []struct {
		name      string
		now       string
		inPeak    bool
		until     string // InPeak: end of the current window
		nextStart string // !InPeak: start of the next window
	}{
		{"monday before the first window", "2026-09-21 00:30", false, "", "2026-09-21 01:00"},
		{"first window starts inclusive", "2026-09-21 01:00", true, "2026-09-21 04:00", ""},
		{"inside the first window", "2026-09-21 02:15", true, "2026-09-21 04:00", ""},
		{"first window ends exclusive", "2026-09-21 04:00", false, "", "2026-09-21 06:00"},
		{"inside the second window", "2026-09-21 09:59", true, "2026-09-21 10:00", ""},
		{"after the last window of the day", "2026-09-21 10:00", false, "", "2026-09-22 01:00"},
		{"friday evening skips the weekend", "2026-09-25 12:00", false, "", "2026-09-28 01:00"},
		{"saturday is off-peak all day", "2026-09-26 02:00", false, "", "2026-09-28 01:00"},
		{"sunday late", "2026-09-27 23:30", false, "", "2026-09-28 01:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := DeepSeek.At(utc(c.now))
			if st.InPeak != c.inPeak {
				t.Fatalf("InPeak = %v, want %v", st.InPeak, c.inPeak)
			}
			if c.inPeak && !st.Until.Equal(utc(c.until)) {
				t.Errorf("Until = %v, want %s", st.Until, c.until)
			}
			if !c.inPeak && !st.NextStart.Equal(utc(c.nextStart)) {
				t.Errorf("NextStart = %v, want %s", st.NextStart, c.nextStart)
			}
		})
	}
}

// The status is computed in UTC whatever zone the caller's clock is in.
func TestDeepSeekPeakStatusIgnoresCallerZone(t *testing.T) {
	msk := time.FixedZone("MSK", 3*3600)
	st := DeepSeek.At(time.Date(2026, 9, 21, 5, 0, 0, 0, msk)) // 02:00 UTC
	if !st.InPeak || !st.Until.Equal(utc("2026-09-21 04:00")) {
		t.Fatalf("got %+v, want in peak until 04:00 UTC", st)
	}
}

func TestScheduleForBaseURL(t *testing.T) {
	for _, c := range []struct {
		url  string
		want bool
	}{
		{"https://api.deepseek.com", true},
		{"https://api.deepseek.com/", true},
		{"https://api.deepseek.com/beta", true},
		{"https://api.deepinfra.com/v1/openai", false}, // DeepSeek weights, other host, no peak pricing
		{"https://api.openai.com/v1", false},
		{"not a url", false},
	} {
		_, ok := ScheduleFor(c.url)
		if ok != c.want {
			t.Errorf("ScheduleFor(%q) ok = %v, want %v", c.url, ok, c.want)
		}
	}
}
