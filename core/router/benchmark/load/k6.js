// Teste de carga do Kyrux com k6 — veja README.md nesta pasta.
//   BASE_URL=http://127.0.0.1:8080 PATH_UNDER_TEST=/produtos/ k6 run k6.js
import http from 'k6/http';
import { check } from 'k6';

const BASE = __ENV.BASE_URL || 'http://127.0.0.1:8080';
const PATH = __ENV.PATH_UNDER_TEST || '/';

export const options = {
  scenarios: {
    ramp: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '15s', target: 32 },
        { duration: '30s', target: 64 },
        { duration: '15s', target: 0 },
      ],
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    http_req_duration: ['p(95)<200', 'p(99)<500'],
  },
};

export default function () {
  const res = http.get(BASE + PATH);
  check(res, { 'status 200': (r) => r.status === 200 });
}
