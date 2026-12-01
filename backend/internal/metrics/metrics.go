package metrics

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	pkgmetrics "github.com/forsen/llm_translator/pkg/metrics"
)

var RequestSecondsBuckets = []float64{
	0.01, 0.025, 0.05, 0.075, 0.1,
	0.2, 0.3, 0.5, 0.75,
	1, 1.5, 2, 3, 5, 7.5,
	10, 15, 20, 30, 45, 60, 90, 120,
}

var (
	HTTPRequestsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "llm_translator",
		Subsystem: "http",
		Name:      "requests_total",
	}, []string{"method", "path", "status"})

	HTTPRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "llm_translator",
		Subsystem: "http",
		Name:      "request_duration_seconds",
		Buckets:   RequestSecondsBuckets,
	}, []string{"method", "path"})

	ActiveConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "llm_translator",
		Subsystem: "http",
		Name:      "active_connections",
	})
)

func Register(reg prometheus.Registerer) {
	reg.MustRegister(HTTPRequestsTotal)
	reg.MustRegister(HTTPRequestDuration)
	reg.MustRegister(ActiveConnections)
}

func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ActiveConnections.Inc()
		defer ActiveConnections.Dec()

		obs := pkgmetrics.NewDurationObserver(HTTPRequestDuration, r.Method)
		ww := &statusWriter{ResponseWriter: w, status: http.StatusOK}

		next.ServeHTTP(ww, r)

		path := chi.RouteContext(r.Context()).RoutePattern()
		if path == "" {
			path = r.URL.Path
		}

		obs.Observe(path)
		HTTPRequestsTotal.WithLabelValues(r.Method, path, strconv.Itoa(ww.status)).Inc()
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
