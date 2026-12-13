// evaluate_load.js — a k6 load test that follows a REAL user's flow, including the
// feature-flag evaluation the counter page makes on load.
//
// Why a second script? counter_load.js only exercises create/increment/get/delete,
// so it never touches GET /api/flags/{key}/evaluate -- the endpoint that writes an
// analytics row on every call. This one does, so it shows the effect of batching
// that log (flags.EvalBatcher) as well as the counter writes.
//
//   k6 run -e BASE_URL=https://counter.example.com loadtest/evaluate_load.js
//
// Same ramp profile as counter_load.js so the two are directly comparable.

import http from "k6/http";
import { check, sleep } from "k6";
import { Trend } from "k6/metrics";

const BASE_URL = (__ENV.BASE_URL || "http://localhost:8080").replace(/\/+$/, "");
const FLAG_KEY = __ENV.FLAG_KEY || "new-button-color";

const flowDuration = new Trend("user_flow_ms", true);

export const options = {
  stages: [
    { duration: "30s", target: 30 },
    { duration: "1m", target: 30 },
    { duration: "20s", target: 60 },
    { duration: "10s", target: 60 },
    { duration: "30s", target: 20 },
    { duration: "20s", target: 20 },
    { duration: "10s", target: 0 },
  ],
  // user_flow_ms is reported but not gated: it is dominated by client<->server
  // round-trip time (9 sequential requests), which depends on where k6 runs.
  thresholds: {
    http_req_failed: ["rate<0.01"],
    http_req_duration: ["p(95)<500", "p(99)<1000"],
  },
};

export default function () {
  const start = Date.now();

  // 1) A new user signs in: their counter id doubles as their flag bucket key.
  const createRes = http.post(`${BASE_URL}/api/counters`, null);
  check(createRes, { "create -> 201": (r) => r.status === 201 });
  if (createRes.status !== 201) {
    sleep(1);
    return;
  }
  const id = createRes.json("id");

  // 2) The page asks which button colour this user gets (writes an analytics row).
  const evalRes = http.get(
    `${BASE_URL}/api/flags/${FLAG_KEY}/evaluate?userId=${encodeURIComponent(id)}`
  );
  check(evalRes, {
    "evaluate -> 200": (r) => r.status === 200,
    "variant is new|old": (r) => ["new", "old"].includes(r.json("variant")),
  });

  // 3) The user clicks a few times.
  for (let i = 1; i <= 5; i++) {
    const incRes = http.post(`${BASE_URL}/api/counters/${id}/increment`);
    check(incRes, {
      "increment -> 200": (r) => r.status === 200,
      "value is correct": (r) => r.json("value") === i,
    });
  }

  // 4) Clean up so the counters table doesn't grow during the test.
  const delRes = http.del(`${BASE_URL}/api/counters/${id}`);
  check(delRes, { "delete -> 204": (r) => r.status === 204 });

  flowDuration.add(Date.now() - start);
  sleep(Math.random() * 0.5);
}
