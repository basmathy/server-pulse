"""Проверка работающего HTTP API. Достаточно стандартной библиотеки Python."""
import json
import os
import time
from urllib.request import Request, urlopen

base = os.environ.get("BASE", "http://127.0.0.1:8080").rstrip("/")
headers = {"Host": "pulse.test", "Content-Type": "application/json"}
query = "/analyze?server_id=demo"


def post(x):
    event = {"server_id": "demo", "cpu": x, "rps": 120, "timestamp": int(time.time())}
    req = Request(base + "/metrics", json.dumps(event).encode(), headers)
    with urlopen(req, timeout=5) as response:
        return json.load(response)


def read():
    with urlopen(Request(base + query, headers=headers), timeout=5) as resp:
        print("GET", resp.headers.get("X-Cache"), json.load(resp))


for batch in range(8):
    for i in range(50):
        normal = post(39 + i % 2)
    result = post(96)
    if not result["anomaly"]:
        raise RuntimeError("Ожидалась аномалия. Проверьте параллельную нагрузку.")
    if not batch:
        print("Норма", normal)
        print("Скачок", result)
print("Получено 8 аномалий")
read()
read()
