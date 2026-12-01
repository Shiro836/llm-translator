// Package pricing knows provider price schedules that change with the time of
// day, so the UI can warn before a batch runs into a more expensive period.
package pricing

import (
	"net/url"
	"time"
)

// Window is one peak-price interval of a day, in minutes since 00:00 UTC;
// Start is inclusive, End exclusive.
type Window struct {
	Start, End int
}

// Schedule is a provider's weekly peak-price windows. Every time not inside a
// window is off-peak.
type Schedule struct {
	Provider string
	// Days are the weekdays the windows apply on.
	Days []time.Weekday
	// Windows are sorted by Start and do not overlap.
	Windows []Window
	// PeakMultiplier is the peak price relative to off-peak.
	PeakMultiplier int
	// Note is what the schedule does NOT model, shown next to it.
	Note string
	// Source is where the schedule was read from.
	Source string
}

// DeepSeek is the official API's schedule (api-docs.deepseek.com/quick_start/pricing,
// read 2026-09-22): peak 01:00–04:00 and 06:00–10:00 UTC, Monday–Friday, at
// twice the off-peak price; everything else, weekends included, is off-peak.
var DeepSeek = Schedule{
	Provider:       "DeepSeek",
	Days:           []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday},
	Windows:        []Window{{Start: 1 * 60, End: 4 * 60}, {Start: 6 * 60, End: 10 * 60}},
	PeakMultiplier: 2,
	Note:           "Chinese public holidays are off-peak in full; they are not taken into account here.",
	Source:         "https://api-docs.deepseek.com/quick_start/pricing",
}

// deepSeekHost is the official API host. DeepSeek weights served by another
// host (e.g. DeepInfra) are billed by that host and have no peak pricing.
const deepSeekHost = "api.deepseek.com"

// ScheduleFor returns the peak schedule of the endpoint at baseURL, if its
// provider has one.
func ScheduleFor(baseURL string) (Schedule, bool) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() != deepSeekHost {
		return Schedule{}, false
	}
	return DeepSeek, true
}

// Status is where a moment falls in a schedule.
type Status struct {
	InPeak bool
	// Until is the end of the current peak window (InPeak only).
	Until time.Time
	// NextStart is the start of the next peak window (!InPeak only).
	NextStart time.Time
}

// At reports the status at now. Times are UTC whatever now's zone is.
func (s Schedule) At(now time.Time) Status {
	now = now.UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	// Eight days reach the next window from any point of any week.
	for d := 0; d <= 7; d++ {
		day := midnight.AddDate(0, 0, d)
		if !s.appliesOn(day.Weekday()) {
			continue
		}
		for _, w := range s.Windows {
			start := day.Add(time.Duration(w.Start) * time.Minute)
			end := day.Add(time.Duration(w.End) * time.Minute)
			if !now.Before(start) && now.Before(end) {
				return Status{InPeak: true, Until: end}
			}
			if now.Before(start) {
				return Status{NextStart: start}
			}
		}
	}
	return Status{}
}

func (s Schedule) appliesOn(wd time.Weekday) bool {
	for _, d := range s.Days {
		if d == wd {
			return true
		}
	}
	return false
}
