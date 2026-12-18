import http from "k6/http";
import { check } from "k6";
import { Trend, Counter } from "k6/metrics";

// Open-loop constant-arrival-rate benchmark driver for B0-B7.
// Usage: k6 run -e SCENARIO=B1 -e RPS=2000 -e TARGET=https://localhost:8443 loadtest/b0_b7_constant_rate.js

const scenario = __ENV.SCENARIO || "B1";
const target = __ENV.TARGET || "https://localhost:8443";
const rps = parseInt(__ENV.RPS || "1000", 10);

const okDuration = new Trend("ok_2xx_duration", true);
const shedCount = new Counter("shed_or_limited");

export const options = {
  insecureSkipTLSVerify: true,
  scenarios: {
    open_loop: {
      executor: "constant-arrival-rate",
      rate: rps,
      timeUnit: "1s",
      duration: __ENV.DURATION || "150s",
      preAllocatedVUs: 100,
      maxVUs: 1000,
    },
  },
};

export default function () {
  let path = "/work";
  if (scenario === "B0" || scenario === "B1") path = "/ping";
  if (scenario === "B7" && Math.random() < 0.05) path = "/slow?ms=2000";

  const res = http.get(`${target}${path}`, {
    headers: { "X-Api-Key": `bench-${__VU % 10}` },
    timeout: "5s",
  });

  if (res.status >= 200 && res.status < 300) {
    okDuration.add(res.timings.duration);
  } else if (res.status === 429 || res.status === 503) {
    shedCount.add(1);
  }

  check(res, {
    "no unexpected 500/502": (r) => r.status !== 500 && r.status !== 502,
  });
}
