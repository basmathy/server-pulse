package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	_ "net/http/pprof"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"
)

const window = 50

var (
	idPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,48}$")
	events    = promauto.NewCounter(prometheus.CounterOpts{Name: "pulse_events_total", Help: "Accepted CPU measurements"})
	alarms    = promauto.NewCounter(prometheus.CounterOpts{Name: "pulse_anomalies_total", Help: "CPU outliers"})
	hits      = promauto.NewCounter(prometheus.CounterOpts{Name: "pulse_cache_hits_total", Help: "Analysis served from cache"})
	latency   = promauto.NewHistogram(prometheus.HistogramOpts{Name: "pulse_post_seconds", Help: "Processing time of POST /metrics", Buckets: []float64{.0005, .001, .002, .005, .01, .025, .05, .1, .25, .5, 1, 2}})
)

type Reading struct {
	Server    string   `json:"server_id"`
	Timestamp int64    `json:"timestamp"`
	CPU       *float64 `json:"cpu"`
	RPS       *float64 `json:"rps"`
}

type Summary struct {
	Current float64  `json:"cpu"`
	Average float64  `json:"average_cpu"`
	Count   int      `json:"window_size"`
	Ready   bool     `json:"baseline_ready"`
	Z       *float64 `json:"z_score"`
	Anomaly bool     `json:"anomaly"`
}

// Последний замер стоит первым. Для проверки берём только предыдущие 50.
func summarize(xs []float64) Summary {
	n := min(len(xs), window)
	s := Summary{Current: xs[0], Count: n, Ready: len(xs) > window}
	for _, v := range xs[:n] {
		s.Average += v
	}
	s.Average /= float64(n)
	if !s.Ready {
		return s
	}
	var mean, variance float64
	for _, v := range xs[1 : window+1] {
		mean += v
	}
	mean /= window
	for _, v := range xs[1 : window+1] {
		variance += (v - mean) * (v - mean)
	}
	sigma := math.Sqrt(variance / window)
	delta := xs[0] - mean
	if sigma < 1e-9 {
		s.Anomaly = math.Abs(delta) > 1e-9
	} else {
		z := delta / sigma
		s.Z = &z
		s.Anomaly = math.Abs(z) > 2
	}
	return s
}

func decode(values []string) (Summary, error) {
	if len(values) == 0 {
		return Summary{}, redis.Nil
	}
	data := make([]float64, len(values))
	for i, v := range values {
		x, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return Summary{}, err
		}
		data[i] = x
	}
	return summarize(data), nil
}

type result struct {
	data Summary
	err  error
}
type job struct {
	ctx   context.Context
	input Reading
	done  chan result
}
type service struct {
	db    *redis.Client
	queue chan job
}

func key(id string) string { return "pulse:" + id }

// Одна транзакция на событие. Остальные реплики видят целое окно.
func (s *service) record(ctx context.Context, r Reading) (Summary, error) {
	k := key(r.Server)
	pipe := s.db.TxPipeline()
	pipe.LPush(ctx, k, *r.CPU)
	pipe.LTrim(ctx, k, 0, window)
	pipe.Expire(ctx, k, time.Hour)
	pipe.Del(ctx, k+":cache")
	values := pipe.LRange(ctx, k, 0, window)
	if _, err := pipe.Exec(ctx); err != nil {
		return Summary{}, err
	}
	return decode(values.Val())
}

func (s *service) worker() {
	for j := range s.queue {
		data, err := s.record(j.ctx, j.input)
		if err == nil {
			events.Inc()
			if data.Anomaly {
				alarms.Inc()
			}
		}
		j.done <- result{data, err}
	}
}

func send(w http.ResponseWriter, data Summary) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

func (s *service) receive(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	defer func() { latency.Observe(time.Since(start).Seconds()) }()
	var m Reading
	raw := http.MaxBytesReader(w, r.Body, 4096)
	d := json.NewDecoder(raw)
	d.DisallowUnknownFields()
	if d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF || !idPattern.MatchString(m.Server) || m.Timestamp <= 0 || m.CPU == nil || *m.CPU < 0 || *m.CPU > 100 || m.RPS == nil || *m.RPS < 0 {
		http.Error(w, "invalid server_id, timestamp, cpu or rps", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	j := job{ctx, m, make(chan result, 1)}
	select {
	case s.queue <- j:
	case <-ctx.Done():
		http.Error(w, "busy", 503)
		return
	}
	select {
	case out := <-j.done:
		if out.err != nil {
			http.Error(w, "storage unavailable", 503)
			return
		}
		send(w, out.data)
	case <-ctx.Done():
		http.Error(w, "timeout", 504)
	}
}

// WATCH защищает от записи устаревшего результата после нового измерения.
func (s *service) analyze(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := q.Get("server_id")
	if !idPattern.MatchString(id) {
		http.Error(w, "invalid server_id", 400)
		return
	}
	ctx := r.Context()
	k := key(id)
	cache := k + ":cache"
	fresh := q.Get("fresh") == "1"
	var data Summary
	if !fresh {
		b, err := s.db.Get(ctx, cache).Bytes()
		if err == nil && json.Unmarshal(b, &data) == nil {
			hits.Inc()
			w.Header().Set("X-Cache", "HIT")
			send(w, data)
			return
		}
	}
	w.Header().Set("X-Cache", "MISS")
	err := s.db.Watch(ctx, func(tx *redis.Tx) error {
		values, e := tx.LRange(ctx, k, 0, window).Result()
		if e != nil {
			return e
		}
		data, e = decode(values)
		if e != nil || fresh {
			return e
		}
		b, e := json.Marshal(data)
		if e != nil {
			return e
		}
		_, e = tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
			p.Set(ctx, cache, b, 30*time.Second)
			return nil
		})
		if errors.Is(e, redis.TxFailedErr) {
			return nil
		}
		return e
	}, k)
	if errors.Is(err, redis.Nil) {
		http.Error(w, "no data", 404)
		return
	}
	if err != nil {
		http.Error(w, "storage unavailable", 503)
		return
	}
	send(w, data)
}

func (s *service) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /metrics", s.receive)
	mux.HandleFunc("GET /analyze", s.analyze)
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		if s.db.Ping(r.Context()).Err() != nil {
			http.Error(w, "redis unavailable", 503)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	return mux
}

func main() {
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "127.0.0.1:6379"
	}
	db := redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1, DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second})
	s := &service{db, make(chan job, 256)}
	go s.worker()
	go func() { log.Print(http.ListenAndServe("127.0.0.1:6060", nil)) }()
	srv := http.Server{Addr: ":8080", Handler: s.routes(), ReadTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	log.Print("Server Pulse listening on :8080")
	log.Fatal(srv.ListenAndServe())
}
