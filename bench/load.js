// One k6 script for every benchmark. run.py sets the options through
// environment variables.
//
//   MODE=rate   send RATE requests per second, whether or not replies are slow
//   MODE=max    CLIENTS clients send as fast as they get replies
//   CLIENTS=n   clients that are ready from the start; k6 is slow to add more later
//   STEP=n      after the warm-up, change from RATE to n requests per second
import http from 'k6/http';

const env = (name, fallback) => __ENV[name] || fallback;
const target = env('TARGET', 'http://127.0.0.1:8080/bench');
const warmup = Number(env('WARMUP', 3));
const duration = Number(env('DURATION', 15));
const rate = Number(env('RATE', 100));

function scenario(phase, start, seconds, perSecond) {
  const common = { startTime: `${start}s`, duration: `${seconds}s`, tags: { phase }, gracefulStop: '15s' };
  if (env('MODE', 'rate') === 'max') {
    return { executor: 'constant-vus', vus: Number(env('CLIENTS', 50)), ...common };
  }
  // A fixed rate, because clients that wait for a slow server send less and so
  // hide the problem ("coordinated omission").
  return { executor: 'constant-arrival-rate', rate: perSecond, timeUnit: '1s', preAllocatedVUs: Number(env('CLIENTS', 300)), maxVUs: 1500, ...common };
}

export const options = {
  discardResponseBodies: true,
  scenarios: {
    warmup: scenario('warmup', 0, warmup, rate),
    measure: scenario('measure', warmup, duration, Number(env('STEP', rate))),
  },
  summaryTrendStats: ['avg', 'min', 'med', 'p(95)', 'p(99)', 'max', 'count'],
  // k6 reports a phase on its own only if a threshold names it. These always pass.
  thresholds: {
    'http_req_duration{phase:measure}': ['max>=0'],
    'http_req_failed{phase:measure}': ['rate>=0'],
    'http_reqs{phase:measure}': ['count>=0'],
    'dropped_iterations{scenario:measure}': ['count>=0'],
  },
};

export default function () {
  http.get(target);
}

export function handleSummary(data) {
  return { [env('SUMMARY', 'summary.json')]: JSON.stringify(data.metrics) };
}
