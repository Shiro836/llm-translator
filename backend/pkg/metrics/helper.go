package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type HistogramVec interface {
	WithLabelValues(lvs ...string) prometheus.Observer
}

type DurationObserver struct {
	histogram HistogramVec
	labels    []string
	start     time.Time
}

func NewDurationObserver(histogram HistogramVec, labels ...string) *DurationObserver {
	return &DurationObserver{
		histogram: histogram,
		labels:    labels,
		start:     time.Now(),
	}
}

func (o *DurationObserver) Observe(additionalLabels ...string) {
	allLabels := append(o.labels, additionalLabels...)
	o.histogram.WithLabelValues(allLabels...).Observe(time.Since(o.start).Seconds())
}
