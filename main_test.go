package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func stats(history []float64, current float64) (float64, bool) {
	xs := []float64{current}
	for i := len(history) - 1; i >= 0; i-- {
		xs = append(xs, history[i])
	}
	s := summarize(xs)
	return s.Average, s.Anomaly
}

func TestWindow(t *testing.T) {
	base := make([]float64, 50)
	for i := range base {
		base[i] = 40
	}
	if mean, flag := stats(base[:49], 90); flag || mean != 41 {
		t.Fatal("warm-up", mean, flag)
	}
	if _, flag := stats(base, 40); flag {
		t.Fatal("constant stream")
	}
	if mean, flag := stats(base, 90); mean != 41 || !flag {
		t.Fatal("step", mean, flag)
	}
	for i := range base {
		base[i] = 39 + float64(i%2)*2
	}
	if _, flag := stats(base, 42); flag {
		t.Fatal("exactly two sigma")
	}
	if _, flag := stats(base, 37); !flag {
		t.Fatal("negative outlier")
	}
}

// Оцениваем прогноз, сделанный ДО появления следующего наблюдения.
func TestSynthetic(t *testing.T) {
	rng := rand.New(rand.NewSource(73))
	h := make([]float64, 50)
	for i := range h {
		h[i] = 40 + rng.NormFloat64()
	}
	forecast, _ := stats(h[:49], h[49])
	var correct, normal, fp, tp, anomalies int
	for i := 0; i < 2000; i++ {
		spike := i%73 == 0
		next := 40 + rng.NormFloat64()
		if spike {
			next += 40
		}
		if math.Abs(forecast-next) <= 0.1*next {
			correct++
		}
		avg, flag := stats(h, next)
		forecast = avg
		if spike {
			anomalies++
			if flag {
				tp++
			}
		} else {
			normal++
			if flag {
				fp++
			}
		}
		h = append(h[1:], next)
	}
	accuracy := float64(correct) / 2000
	fpr := float64(fp) / float64(normal)
	t.Logf("n=2000 accuracy=%.2f%% FPR=%.2f%% spikes=%d/%d", accuracy*100, fpr*100, tp, anomalies)
	if accuracy <= .70 || fpr >= .10 || tp != anomalies {
		t.Fail()
	}
}

func TestHTTPWithRedis(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set TEST_REDIS_ADDR to run integration test")
	}
	db := redis.NewClient(&redis.Options{Addr: addr})
	defer db.Close()
	id := fmt.Sprintf("test-%d", time.Now().UnixNano())
	defer db.Del(context.Background(), key(id), key(id)+":cache")
	one, two := &service{db, make(chan job)}, &service{db, make(chan job)}
	go one.worker()
	go two.worker()
	defer close(one.queue)
	defer close(two.queue)
	a, b := one.routes(), two.routes()
	call := func(h http.Handler, method, url, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, url, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %d: %s", url, w.Code, w.Body.String())
		}
		return w
	}
	url := "/analyze?server_id=" + id
	call(a, "GET", url, "", 404)
	call(a, "POST", "/metrics", "{}", 400)
	post := func(handler http.Handler, x int) *httptest.ResponseRecorder {
		payload := fmt.Sprintf(`{"server_id":"%s","cpu":%d,"rps":90,"timestamp":1}`, id, x)
		return call(handler, "POST", "/metrics", payload, 200)
	}
	for i := 0; i < 80; i++ {
		post([]http.Handler{a, b}[i%2], 39+2*(i%2))
	}
	call(a, "GET", url, "", 200)
	if call(b, "GET", url, "", 200).Header().Get("X-Cache") != "HIT" {
		t.Fatal("missing cache hit")
	}
	post(a, 90)
	w := call(b, "GET", url, "", 200)
	var data struct {
		Anomaly bool    `json:"anomaly"`
		Mean    float64 `json:"average_cpu"`
	}
	if w.Header().Get("X-Cache") != "MISS" || json.Unmarshal(w.Body.Bytes(), &data) != nil || !data.Anomaly || math.Abs(data.Mean-41.02) > 1e-8 {
		t.Fatal(w.Body.String())
	}
	call(a, "GET", "/metrics", "", 200)
}
