import http from 'k6/http';
import { check } from 'k6';

const BASE_URL = __ENV.BASE_URL || 'https://api.aestheticinfra.com/api/v1';
const SKU_ID = __ENV.SKU_ID || 'SKU-BOTTLE-BLUE-500ML';
const BASE_RPS = Number(__ENV.BASE_RPS || 20);
const PEAK_RPS = Number(__ENV.PEAK_RPS || 200);
const WARMUP = __ENV.WARMUP || '15s';
const BURST = __ENV.BURST || '10s';
const RECOVERY = __ENV.RECOVERY || '15s';
const MAX_VUS = Number(__ENV.MAX_VUS || 500);
const PARAMS = { headers: { 'User-Agent': 'CommerceLab-LoadTest-k6/1.0' } };

export const options = {
  scenarios: {
    flash_burst: {
      executor: 'ramping-arrival-rate',
      startRate: BASE_RPS,
      timeUnit: '1s',
      preAllocatedVUs: Math.min(MAX_VUS, Math.max(32, BASE_RPS * 2)),
      maxVUs: MAX_VUS,
      stages: [
        { target: BASE_RPS, duration: WARMUP },
        { target: PEAK_RPS, duration: '2s' },
        { target: PEAK_RPS, duration: BURST },
        { target: BASE_RPS, duration: '2s' },
        { target: BASE_RPS, duration: RECOVERY },
      ],
    },
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    http_req_duration: ['p(95)<500'],
    dropped_iterations: ['count==0'],
  },
};

export default function () {
  const slot = __ITER % 10;
  const path = slot < 5
    ? `${BASE_URL}/products?limit=10`
    : slot < 8
      ? `${BASE_URL}/inventory/availability?skuIds=${encodeURIComponent(SKU_ID)}&warehouse=ALL`
      : `${BASE_URL}/promotions/active`;
  const res = http.get(path, PARAMS);
  check(res, { 'status 200': (r) => r.status === 200 });
}
