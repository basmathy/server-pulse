import os
import random
import time

from locust import FastHttpUser, constant_throughput, task

users = int(os.getenv("CLIENTS", "50"))
target = int(os.getenv("RPS", "500"))


class Agent(FastHttpUser):
    wait_time = constant_throughput(target / users)

    @task
    def report(self):
        value = 93 if random.random() < 0.01 else random.uniform(35, 44)
        self.client.post(
            "/metrics",
            headers={"Host": "pulse.test"},
            json={"server_id": "load-01", "cpu": value,
                  "timestamp": int(time.time()), "rps": target},
        )
