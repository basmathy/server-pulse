## Server Pulse

Сервис принимает метрики серверов и выявляет скачки загрузки CPU. Для каждого `server_id` в Redis хранится отдельная история. Замеры обрабатываются в порядке записи в Redis без сортировки по `timestamp`.

Для прогноза берётся среднее по последним 50 замерам. С 51-го замера сервис сравнивает загрузку CPU с предыдущими 50 значениями. При `|z| > 2` в ответе возвращается `anomaly: true`. При почти нулевом стандартном отклонении проверяется абсолютная разница со средним.

## Локальный запуск

Для запуска нужны Go 1.22+ и Redis. Команды рассчитаны на Bash и выполняются из корня проекта. Если Redis уже запущен, достаточно `go run .`.

```bash
docker run -d --rm --name pulse-redis -p 127.0.0.1:6379:6379 redis:7.4-alpine
go run .
```

Сервис доступен по адресу `http://127.0.0.1:8080`. Адрес Redis задаётся в `REDIS_ADDR`, по умолчанию `127.0.0.1:6379`. `GET /health` проверяет процесс, `GET /ready` проверяет связь с Redis.

## HTTP API

`POST /metrics` принимает JSON размером до 4096 байт. Поле `timestamp` содержит время Unix в секундах, `cpu` задаётся в процентах от 0 до 100, `rps` задаёт неотрицательное число запросов в секунду на сервере-источнике. В `server_id` допустимы от 1 до 48 латинских букв, цифр, дефисов и подчёркиваний.

```bash
curl -fsS -H 'Host: pulse.test' -H 'Content-Type: application/json' \
  -d '{"server_id":"server-01","cpu":40,"timestamp":1797768000,"rps":180}' \
  http://127.0.0.1:8080/metrics
curl -i -H 'Host: pulse.test' 'http://127.0.0.1:8080/analyze?server_id=server-01'
```

`GET /analyze` возвращает последний результат или `404`, если для сервера нет данных. Ответ кешируется на 30 секунд. Новая запись сбрасывает кеш. Заголовок `X-Cache` принимает значение `HIT` или `MISS`. Параметр `fresh=1` отключает кеш для текущего запроса.

## Развёртывание в Kubernetes

Пример рассчитан на новый кластер Kubernetes 1.31+ с Docker, Kind, `kubectl` и Helm 3.17+. Команды устанавливают компоненты уровня кластера. В этой конфигурации Metrics Server не проверяет сертификат kubelet, а Redis работает без пароля и постоянного хранилища. Redis хранит историю в течение часа после последней записи. При нехватке памяти `allkeys-lru` может удалить её раньше.

```bash
kind create cluster --name pulse-lab
kubectl config current-context
docker build -t server-pulse:local .
kind load docker-image server-pulse:local --name pulse-lab
kubectl create namespace pulse

helm repo add metrics-server https://kubernetes-sigs.github.io/metrics-server/
helm repo add nginx-stable https://helm.nginx.com/stable
helm repo add bitnami https://charts.bitnami.com/bitnami
helm upgrade --install metrics-server metrics-server/metrics-server --version 3.13.0 \
  -n kube-system --set 'args[0]=--kubelet-insecure-tls' --wait
helm upgrade --install pulse-front nginx-stable/nginx-ingress --version 2.9.2 \
  -n pulse -f infra/nginx.yaml --skip-crds --wait
helm upgrade --install cache bitnami/redis --version 28.3.20 \
  -n pulse -f infra/redis.yaml --wait
kubectl -n pulse apply -f k8s/stack.yaml
kubectl -n pulse rollout status deployment/server-pulse
```

В Minikube вместо создания кластера Kind и загрузки Docker-образа выполняются `minikube start --cpus=4 --memory=6144` и `minikube image build -t server-pulse:local .`. Дальнейшие команды совпадают начиная с `kubectl create namespace pulse`.

Если образ Bitnami недоступен, вместо установки релиза `cache` используется `kubectl -n pulse apply -f infra/redis-fallback.yaml`. Оба варианта создают сервис `lab-redis-master`, поэтому одновременно их запускать нельзя.

Для доступа через Ingress нужен проброс `kubectl -n pulse port-forward svc/pulse-front-nginx-ingress-controller 8080:80`. Порт `8080` должен быть свободен. Заголовок `Host: pulse.test` в примерах нужен только для Ingress.

## Мониторинг

`GET /metrics` отдаёт метрики Prometheus. Дашборды Grafana загружаются из `ConfigMap` с меткой `grafana_dashboard=1`.

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm upgrade --install monitor prometheus-community/kube-prometheus-stack --version 96.9.1 \
  -n pulse -f monitoring/stack.yaml --wait --timeout 10m
kubectl -n pulse apply -f monitoring/resources.yaml
kubectl -n pulse create configmap pulse-views --from-file=dashboards --dry-run=client -o yaml | kubectl apply -n pulse -f -
kubectl -n pulse label configmap pulse-views grafana_dashboard=1 --overwrite

kubectl -n pulse port-forward svc/monitor-grafana 3001:80 &
kubectl -n pulse port-forward svc/monitor-kube-prometheus-st-prometheus 9090:9090 &
kubectl -n pulse port-forward svc/monitor-kube-prometheus-st-alertmanager 9093:9093 &
kubectl -n pulse get secret monitor-grafana -o jsonpath='{.data.admin-password}' | base64 -d
```

Последняя команда выводит пароль пользователя `admin` для [Grafana](http://127.0.0.1:3001). В [Prometheus](http://127.0.0.1:9090/targets?search=server-pulse) обе реплики должны получить статус `UP`.

Через 20 секунд после появления обеих целей можно запустить `python3 tests/demo.py` с открытым пробросом Ingress. Сценарий имитирует восемь скачков CPU и выводит заголовок `X-Cache` для двух последовательных запросов. Если за минуту зарегистрировано больше пяти аномалий, в [Alertmanager](http://127.0.0.1:9093) появляется предупреждение `CpuSpikes`. Внешняя отправка отключена.

## Тесты

Без `TEST_REDIS_ADDR` команда `go test ./...` пропускает интеграционный тест.

```bash
go vet ./...
TEST_REDIS_ADDR=127.0.0.1:6379 go test -count=1 -v ./...
```

Для нагрузочного теста с Locust нужны Python 3.11+ и запущенный сервис или проброс Ingress.

```bash
python3 -m venv .venv
.venv/bin/pip install -r tests/requirements.txt
bash load-test.sh 500 5m
```

Аргументы `load-test.sh` задают целевой RPS и длительность. По умолчанию 50 клиентов отправляют запросы на `http://127.0.0.1:8080`. Переменные `CLIENTS` и `BASE` меняют число клиентов и адрес. Отчёты сохраняются в `results/`.

Профиль CPU локального процесса за 15 секунд можно снять под нагрузкой командой `go tool pprof -top 'http://127.0.0.1:6060/debug/pprof/profile?seconds=15'`.

## Нагрузка внутри кластера

Сценарий `tests/ingress-load.sh` отправляет запросы через NGINX без проброса портов. В корне проекта нужен Linux-бинарник `vegeta` для архитектуры узла. Сценарий проверен с Vegeta 12.12.0. Изменение числа реплик можно отслеживать командой `kubectl -n pulse get hpa -w`.

```bash
kubectl -n pulse run pulse-bench --image=server-pulse:local --image-pull-policy=Never --command -- sleep 1800
kubectl -n pulse wait --for=condition=Ready pod/pulse-bench --timeout=90s
kubectl -n pulse cp vegeta pulse-bench:/tmp/vegeta
kubectl -n pulse exec pulse-bench -- chmod +x /tmp/vegeta
kubectl -n pulse cp tests/ingress-load.sh pulse-bench:/tmp/load.sh
kubectl -n pulse exec pulse-bench -- sh /tmp/load.sh 500 5m
kubectl -n pulse exec pulse-bench -- sh /tmp/load.sh 1100 1m
kubectl -n pulse describe hpa server-pulse
kubectl -n pulse delete pod pulse-bench
```
