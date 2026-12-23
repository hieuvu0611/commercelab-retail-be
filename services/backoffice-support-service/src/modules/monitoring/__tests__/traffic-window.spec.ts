import { parseMetrics } from '../metrics-parser';
import { TrafficWindow } from '../traffic-window';
import { SeriesSpec, exposition } from './exposition';

const scrape = (series: SeriesSpec[], startTime = 100) => parseMetrics(exposition(series, [], startTime));

const products = (ok: number, failed: number, fast: number): SeriesSpec => ({
  path: '/api/v1/products',
  status: { '200': ok, ...(failed ? { '500': failed } : {}) },
  buckets: { '0.1': fast, '0.25': ok + failed, '+Inf': ok + failed },
});

describe('TrafficWindow', () => {
  it('has no rates from a single baseline scrape', () => {
    const window = new TrafficWindow();

    window.observe(scrape([products(50, 0, 50)]), 1000);

    expect(window.rates(1000)).toEqual({ count: 0, rps: null, errorRatePct: null, p95Ms: null });
  });

  it('derives rps, error rate and p95 from the change between scrapes', () => {
    const window = new TrafficWindow();
    window.observe(scrape([products(50, 0, 50)]), 1000);

    window.observe(scrape([products(68, 2, 68)]), 3000);

    expect(window.rates(3000)).toEqual({ count: 20, rps: 10, errorRatePct: 10, p95Ms: 175 });
  });

  it('counts a series that first appears after the baseline in full', () => {
    const window = new TrafficWindow();
    window.observe(scrape([]), 1000);

    window.observe(scrape([products(0, 4, 4)]), 2000);

    expect(window.rates(2000)).toMatchObject({ count: 4, errorRatePct: 100 });
  });

  it('reports zero rps but no error rate or latency when nothing was requested', () => {
    const window = new TrafficWindow();
    window.observe(scrape([products(5, 0, 5)]), 1000);

    window.observe(scrape([products(5, 0, 5)]), 2000);

    expect(window.rates(2000)).toEqual({ count: 0, rps: 0, errorRatePct: null, p95Ms: null });
  });

  it('counts from zero after the process restarted, even if the counter grew', () => {
    const window = new TrafficWindow();
    window.observe(scrape([products(5, 0, 5)], 100), 1000);

    window.observe(scrape([products(8, 0, 8)], 200), 2000);

    expect(window.rates(2000).count).toBe(8);
  });

  it('counts from zero when a counter went backwards', () => {
    const window = new TrafficWindow();
    window.observe(scrape([products(50, 0, 50)]), 1000);

    window.observe(scrape([products(3, 0, 3)]), 2000);

    expect(window.rates(2000).count).toBe(3);
  });

  it('caps a p95 beyond the last bucket at the highest finite bound', () => {
    const window = new TrafficWindow();
    window.observe(scrape([]), 1000);

    window.observe(scrape([{ path: '/x', status: { '200': 10 }, buckets: { '2.5': 0, '5': 0, '+Inf': 10 } }]), 2000);

    expect(window.rates(2000).p95Ms).toBe(5000);
  });

  it('forgets samples older than the window', () => {
    const window = new TrafficWindow();
    window.observe(scrape([]), 1000);
    window.observe(scrape([products(9, 0, 9)]), 2000);

    expect(window.rates(30000)).toEqual({ count: 0, rps: null, errorRatePct: null, p95Ms: null });
  });
});
