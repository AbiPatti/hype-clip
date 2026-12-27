// Package metrics defines the numbers the services publish at /metrics for Prometheus to collect.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// buckets are fine around 50 ms, the latency target, because a percentile read from a histogram is
// only as precise as the bucket it falls in.
var buckets = []float64{.001, .002, .003, .005, .0075, .01, .015, .02, .03, .04, .05, .075, .1, .15, .25, .5, 1, 2.5, 5}

var (
	// Delivery is how long after a second of chat ended hype confirmed it was stored. It includes
	// waiting in ingest's buffer and every retry, so a stall can't hide from it.
	Delivery = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "hypeclip_delivery_seconds", Buckets: buckets,
		Help: "Time from the end of a second of chat until hype confirmed it.",
	})
	Delivered = promauto.NewCounter(prometheus.CounterOpts{
		Name: "hypeclip_delivered_messages_total", Help: "Messages hype confirmed.",
	})
	Failed = promauto.NewCounter(prometheus.CounterOpts{
		Name: "hypeclip_failed_calls_total", Help: "Calls to hype that failed and were retried.",
	})
	Dropped = promauto.NewCounter(prometheus.CounterOpts{
		Name: "hypeclip_dropped_messages_total", Help: "Messages ingest gave up on because its buffer was full.",
	})
	Batch = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "hypeclip_batch_seconds", Buckets: buckets,
		Help: "Time hype took to answer IngestBatch, including waiting its turn.",
	})
	Scored = promauto.NewCounter(prometheus.CounterOpts{
		Name: "hypeclip_scored_messages_total", Help: "Messages hype counted and scored.",
	})
	redis = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "hypeclip_redis_seconds", Buckets: buckets,
		Help: "Time for one round trip to Redis, by step.",
	}, []string{"step"})
)

// Since records the time from start.
func Since(o prometheus.Observer, start time.Time) { o.Observe(time.Since(start).Seconds()) }

// Redis records one round trip that began at start.
func Redis(step string, start time.Time) { Since(redis.WithLabelValues(step), start) }

func Handler() http.Handler { return promhttp.Handler() }
