import { parseMetrics } from '../metrics-parser';
import { MonitorState } from '../monitor-state';
import { SeriesSpec, exposition } from './exposition';

const GATEWAY = 'api-gateway';
const ORDER = 'order-checkout-service';

const newState = (expectedInstances = 1) =>
  new MonitorState([GATEWAY, ORDER].map((id) => ({ id, expectedInstances })), ['postgres'], 0);

const applyScrape = (state: MonitorState, id: string, result: ReturnType<typeof parseMetrics> | null, at: number) =>
  state.applyScrapes(id, new Map([['10.0.0.1', result]]), at);

const traffic = (ok: number, failed: number, slow = 0): SeriesSpec => ({
  path: '/api/v1/products',
  status: { '200': ok, '500': failed },
  buckets: { '0.1': ok + failed - slow, '0.5': ok + failed - slow, '1': ok + failed, '+Inf': ok + failed },
});

const scrape = (series: SeriesSpec[], extra: string[] = [], startTime = 100) =>
  parseMetrics(exposition(series, extra, startTime));

const outbox = (age: number) => [
  'commercelab_outbox_pending_rows 3',
  `commercelab_outbox_oldest_age_seconds ${age}`,
];

const open = (state: MonitorState, now: number) =>
  state.snapshot(now).incidents.filter((i) => i.resolvedAt === null).map((i) => `${i.kind}:${i.target}`);

describe('MonitorState', () => {
  it('starts with every target unknown and every value null', () => {
    const snapshot = newState().snapshot(0);

    expect(snapshot.services[0]).toEqual({
      id: GATEWAY,
      status: 'UNKNOWN',
      since: '1970-01-01T00:00:00.000Z',
      instancesReady: null,
      instancesExpected: 1,
      windowRequests: null,
      rps: null,
      errorRatePct: null,
      p95Ms: null,
      outboxPending: null,
      outboxOldestSeconds: null,
    });
    expect(snapshot.dependencies).toEqual([{ id: 'postgres', status: 'UNKNOWN', since: '1970-01-01T00:00:00.000Z' }]);
    expect(snapshot.series).toEqual([]);
    expect(snapshot.incidents).toEqual([]);
    expect(snapshot.intervalSeconds).toBe(1);
    expect(snapshot.limits).toEqual({
      errorRatePct: 5,
      p95Ms: 500,
      outboxOldestSeconds: 30,
      minRequests: 10,
      windowSeconds: 5,
    });
  });

  it('opens a DOWN incident for a dependency and resolves it when it returns', () => {
    const state = newState();

    state.setStatus('postgres', 'DOWN', 1000);
    state.setStatus('postgres', 'DOWN', 2000);
    expect(state.snapshot(2000).dependencies[0]).toMatchObject({ status: 'DOWN', since: '1970-01-01T00:00:01.000Z' });
    expect(open(state, 2000)).toEqual(['DOWN:postgres']);

    state.setStatus('postgres', 'UP', 5000);

    expect(state.snapshot(5000).incidents).toEqual([
      expect.objectContaining({
        kind: 'DOWN',
        target: 'postgres',
        startedAt: '1970-01-01T00:00:01.000Z',
        resolvedAt: '1970-01-01T00:00:05.000Z',
      }),
    ]);
  });

  it('opens ERRORS above five percent and resolves it once traffic is healthy', () => {
    const state = newState();
    applyScrape(state, GATEWAY, scrape([]), 1000);

    applyScrape(state, GATEWAY, scrape([traffic(10, 10)]), 2000);
    expect(open(state, 2000)).toEqual([`ERRORS:${GATEWAY}`]);

    applyScrape(state, GATEWAY, scrape([traffic(110, 10)]), 8000);
    expect(open(state, 8000)).toEqual([]);
  });

  it('does not judge errors or latency from a handful of requests', () => {
    const state = newState();
    applyScrape(state, GATEWAY, scrape([]), 1000);

    applyScrape(state, GATEWAY, scrape([traffic(0, 3, 3)]), 2000);

    expect(open(state, 2000)).toEqual([]);
    expect(state.snapshot(2000).services[0].windowRequests).toBe(3);
  });

  it('opens SLOW when p95 passes 500 ms', () => {
    const state = newState();
    applyScrape(state, GATEWAY, scrape([]), 1000);

    applyScrape(state, GATEWAY, scrape([traffic(20, 0, 10)]), 2000);

    expect(open(state, 2000)).toEqual([`SLOW:${GATEWAY}`]);
  });

  it('keeps ERRORS open and hides values while the scrape fails', () => {
    const state = newState();
    applyScrape(state, GATEWAY, scrape([]), 1000);
    applyScrape(state, GATEWAY, scrape([traffic(0, 20)]), 2000);

    applyScrape(state, GATEWAY, null, 3000);

    expect(open(state, 3000)).toEqual([`ERRORS:${GATEWAY}`]);
    expect(state.snapshot(3000).services[0]).toMatchObject({ rps: null, errorRatePct: null, p95Ms: null });
  });

  it('hides values of a service that is down', () => {
    const state = newState();
    applyScrape(state, ORDER, scrape([], outbox(1)), 1000);

    state.setStatus(ORDER, 'DOWN', 2000);

    expect(state.snapshot(2000).services[1]).toMatchObject({ outboxPending: null, outboxOldestSeconds: null });
  });

  it('keeps BACKLOG open while the outbox age is unknown', () => {
    const state = newState();

    applyScrape(state, ORDER, scrape([], outbox(45)), 1000);
    applyScrape(state, ORDER, scrape([]), 2000);
    expect(open(state, 2000)).toEqual([`BACKLOG:${ORDER}`]);
    expect(state.snapshot(2000).services[1].outboxOldestSeconds).toBeNull();

    applyScrape(state, ORDER, scrape([], outbox(2)), 3000);
    expect(open(state, 3000)).toEqual([]);
  });

  it('records a resolved RESTART incident when the start time changes', () => {
    const state = newState();
    applyScrape(state, ORDER, scrape([], [], 100), 101000);

    applyScrape(state, ORDER, scrape([], [], 200), 201000);

    expect(state.snapshot(201000).incidents).toEqual([
      expect.objectContaining({
        kind: 'RESTART',
        target: ORDER,
        startedAt: '1970-01-01T00:03:20.000Z',
        resolvedAt: '1970-01-01T00:03:21.000Z',
      }),
    ]);
  });

  it('builds the series from gateway scrapes only, with a gap for a failed one', () => {
    const state = newState();
    applyScrape(state, ORDER, scrape([]), 500);
    applyScrape(state, GATEWAY, scrape([]), 1000);
    applyScrape(state, GATEWAY, scrape([traffic(10, 0)]), 2000);
    applyScrape(state, GATEWAY, null, 3000);

    expect(state.snapshot(3000).series).toEqual([
      { at: '1970-01-01T00:00:01.000Z', rps: null, errorRatePct: null, p95Ms: null },
      { at: '1970-01-01T00:00:02.000Z', rps: 10, errorRatePct: 0, p95Ms: 95 },
      { at: '1970-01-01T00:00:03.000Z', rps: null, errorRatePct: null, p95Ms: null },
    ]);
  });

  it('bounds the series and resolved incidents, newest first, without evicting open ones', () => {
    const state = newState();
    state.setStatus(ORDER, 'DOWN', 1);
    for (let i = 1; i <= 300; i += 1) {
      state.setStatus('postgres', 'DOWN', i * 1000);
      state.setStatus('postgres', 'UP', i * 1000 + 500);
      applyScrape(state, GATEWAY, null, i * 1000);
    }

    const { series, incidents } = state.snapshot(400000);

    expect(series).toHaveLength(180);
    expect(series[179].at).toBe('1970-01-01T00:05:00.000Z');
    expect(incidents).toHaveLength(101);
    expect(incidents[0].startedAt).toBe('1970-01-01T00:05:00.000Z');
    expect(incidents[100]).toMatchObject({ target: ORDER, resolvedAt: null });
  });

  describe('with two instances', () => {
    const both = (first: ReturnType<typeof parseMetrics> | null, second: ReturnType<typeof parseMetrics> | null) =>
      new Map([['10.0.0.1', first], ['10.0.0.2', second]]);
    const kinds = (state: MonitorState) => state.snapshot(9000).incidents.map((i) => `${i.kind}:${i.target}`);

    it('adds their traffic up and never mistakes the second one for a restart', () => {
      const state = newState(2);

      state.applyScrapes(GATEWAY, both(scrape([traffic(50000, 0)], [], 100), scrape([traffic(70000, 0)], [], 107)), 1000);
      state.applyScrapes(GATEWAY, both(scrape([traffic(50010, 0)], [], 100), scrape([traffic(70010, 10)], [], 107)), 2000);

      expect(state.snapshot(2000).services[0]).toMatchObject({ rps: 30, errorRatePct: 33.3 });
      expect(kinds(state)).toEqual([`ERRORS:${GATEWAY}`]);
    });

    it('reports a lost replica while the service stays up and resolves it when it returns', () => {
      const state = newState(2);
      state.setReadyInstances(ORDER, 2, 1000);

      state.setReadyInstances(ORDER, 1, 2000);
      expect(state.snapshot(2000).services[1]).toMatchObject({ status: 'UP', instancesReady: 1, instancesExpected: 2 });
      expect(open(state, 2000)).toEqual([`DOWN:${ORDER} replica`]);

      state.setReadyInstances(ORDER, 2, 3000);
      expect(open(state, 3000)).toEqual([]);
    });

    it('reports one outage of the service when no instance is ready', () => {
      const state = newState(2);

      state.setReadyInstances(ORDER, 1, 1000);
      state.setReadyInstances(ORDER, 0, 2000);

      expect(open(state, 2000)).toEqual([`DOWN:${ORDER}`]);
    });

    it('records a restart when a lost instance comes back under another address', () => {
      const state = newState(2);
      state.applyScrapes(ORDER, both(scrape([], [], 1), scrape([], [], 1)), 2000);
      applyScrape(state, ORDER, scrape([], [], 1), 3000);

      state.applyScrapes(ORDER, new Map([['10.0.0.1', scrape([], [], 1)], ['10.0.0.9', scrape([], [], 4)]]), 5000);

      expect(kinds(state)).toEqual([`RESTART:${ORDER}`]);
    });

    it('does not record a restart for a rolling release', () => {
      const state = newState(2);
      const old = both(scrape([], [], 1), scrape([], [], 1));
      const next = new Map([['10.0.0.3', scrape([], [], 4)], ['10.0.0.4', scrape([], [], 4)]]);

      state.applyScrapes(ORDER, old, 2000);
      state.applyScrapes(ORDER, new Map([...old, ...next]), 5000);
      state.applyScrapes(ORDER, next, 6000);

      expect(kinds(state)).toEqual([]);
    });

    it('takes the outbox backlog once because every instance reads the same table', () => {
      const state = newState(2);

      state.applyScrapes(ORDER, both(scrape([], outbox(45)), scrape([], outbox(44))), 1000);

      expect(state.snapshot(1000).services[1]).toMatchObject({ outboxPending: 3, outboxOldestSeconds: 45 });
    });
  });
});
