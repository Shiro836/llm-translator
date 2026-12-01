package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/forsen/llm_translator/internal/pricing"
)

// peakWarnLead is how close the next peak window must be for the translate
// dialog to warn: a batch started less than an hour before it will most
// likely still be running when the price doubles.
const peakWarnLead = time.Hour

// peakView is the translate dialog's price-schedule block (translate_peak partial).
type peakView struct {
	Provider   string
	Multiplier int
	Windows    string // "01:00–04:00, 06:00–10:00"
	// LocalWindows is [[startISO, endISO], …] for today, converted to the
	// viewer's time zone in the browser.
	LocalWindows string
	Days         string
	Note         string
	InPeak       bool
	Warn         bool
	At           string // end of the current window, or start of the next one
	AtISO        string
	Wait         string // "in 1 h 20 min"
}

// translatePeak renders the price schedule of the endpoint selected in the
// translate dialog, and warns when a peak window is on or about to start. An
// endpoint whose provider has no time-of-day pricing gets an empty body.
func (h *PageHandler) translatePeak(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.URL.Query().Get("endpoint_id"))
	if err != nil {
		http.Error(w, "invalid endpoint_id", http.StatusBadRequest)
		return
	}
	ep, err := h.endpoints.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get endpoint for peak hours", "error", err, "endpoint_id", id)
		http.Error(w, "failed to load endpoint", http.StatusInternalServerError)
		return
	}
	if ep == nil {
		http.Error(w, "endpoint not found", http.StatusNotFound)
		return
	}
	sched, ok := pricing.ScheduleFor(ep.BaseURL)
	if !ok {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	v, err := newPeakView(sched, h.now())
	if err != nil {
		h.logger.Error("build peak hours view", "error", err, "endpoint_id", id)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	h.render.RenderPartial(w, "translate_peak", v)
}

func newPeakView(s pricing.Schedule, now time.Time) (peakView, error) {
	now = now.UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	windows := make([]string, 0, len(s.Windows))
	local := make([][2]string, 0, len(s.Windows))
	for _, win := range s.Windows {
		start := today.Add(time.Duration(win.Start) * time.Minute)
		end := today.Add(time.Duration(win.End) * time.Minute)
		windows = append(windows, start.Format("15:04")+"–"+end.Format("15:04"))
		local = append(local, [2]string{start.Format(time.RFC3339), end.Format(time.RFC3339)})
	}
	localJSON, err := json.Marshal(local)
	if err != nil {
		return peakView{}, fmt.Errorf("encode local windows: %w", err)
	}

	st := s.At(now)
	at := st.NextStart
	if st.InPeak {
		at = st.Until
	}
	atText := at.Format("15:04") + " UTC"
	if !sameDay(at, now) {
		atText = at.Format("Mon 15:04") + " UTC"
	}
	return peakView{
		Provider:     s.Provider,
		Multiplier:   s.PeakMultiplier,
		Windows:      strings.Join(windows, ", "),
		LocalWindows: string(localJSON),
		Days:         weekdays(s.Days),
		Note:         s.Note,
		InPeak:       st.InPeak,
		Warn:         st.InPeak || at.Sub(now) <= peakWarnLead,
		At:           atText,
		AtISO:        at.Format(time.RFC3339),
		Wait:         "in " + waitText(at.Sub(now)),
	}, nil
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// waitText is a coarse duration: "35 min", "1 h 20 min", "1 d 13 h".
func waitText(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	switch {
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m < 24*60:
		if m%60 == 0 {
			return fmt.Sprintf("%d h", m/60)
		}
		return fmt.Sprintf("%d h %d min", m/60, m%60)
	default:
		days, hours := m/(24*60), (m%(24*60))/60
		if hours == 0 {
			return fmt.Sprintf("%d d", days)
		}
		return fmt.Sprintf("%d d %d h", days, hours)
	}
}

// weekdays renders a run of consecutive days as "Mon–Fri", anything else as a list.
func weekdays(days []time.Weekday) string {
	short := func(d time.Weekday) string { return d.String()[:3] }
	if len(days) == 0 {
		return ""
	}
	consecutive := true
	for i := 1; i < len(days); i++ {
		if days[i] != days[i-1]+1 {
			consecutive = false
			break
		}
	}
	if consecutive && len(days) > 2 {
		return short(days[0]) + "–" + short(days[len(days)-1])
	}
	names := make([]string, len(days))
	for i, d := range days {
		names[i] = short(d)
	}
	return strings.Join(names, ", ")
}
