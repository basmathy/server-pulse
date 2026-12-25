#!/bin/sh
# Запуск в отдельном поде namespace pulse с Linux-бинарником Vegeta в /tmp.
set -eu
cd /tmp
rate=${1:-500}
duration=${2:-5m}
# В каждом цикле 99 обычных измерений и один скачок.
awk -v r="$rate" -v ts="$(date +%s)" 'BEGIN {
  for (i=1; i<=100; i++) {
    cpu = i==100 ? 96 : 39+2*(i%2)
    printf "{\"server_id\":\"bench\",\"timestamp\":%d,\"cpu\":%d,\"rps\":%d}\n",ts,cpu,r > ("event" i)
    print "POST http://pulse-front-nginx-ingress-controller/metrics"
    print "Host: pulse.test"
    print "Content-Type: application/json"
    print "@event" i "\n"
  }
}' > targets
./vegeta attack -targets=targets -rate="$rate" -duration="$duration" -output=run.bin
./vegeta report run.bin
