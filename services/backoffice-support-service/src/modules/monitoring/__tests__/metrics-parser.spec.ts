import { parseMetrics } from '../metrics-parser';
import { exposition } from './exposition';

describe('parseMetrics', () => {
  it('reads request counters and histogram buckets per series', () => {
    const scrape = parseMetrics(
      exposition([{ path: '/api/v1/products', status: { '200': 7, '500': 2 }, buckets: { '0.05': 6, '+Inf': 9 } }]),
    );

    expect([...scrape.requests.values()]).toEqual([
      { isError: false, value: 7 },
      { isError: true, value: 2 },
    ]);
    expect([...scrape.buckets.values()]).toEqual([
      { le: 0.05, value: 6 },
      { le: Infinity, value: 9 },
    ]);
  });

  it('ignores health, metrics, event stream and live monitor traffic', () => {
    const paths = [
      '/health',
      '/metrics',
      '/api/v1/notifications/:id/stream',
      '/api/v1/backoffice/reliability/live',
    ];

    const scrape = parseMetrics(
      exposition(paths.map((path) => ({ path, status: { '200': 1 }, buckets: { '+Inf': 1 } }))),
    );

    expect(scrape.requests.size).toBe(0);
    expect(scrape.buckets.size).toBe(0);
  });

  it('reads the start time and outbox gauges, including exponent values and escaped labels', () => {
    const scrape = parseMetrics(
      [
        'commercelab_process_start_time_seconds{service="a \\"quoted\\" one"} 1.7665e+09',
        'commercelab_outbox_pending_rows{service="order-checkout-service"} 7',
        'commercelab_outbox_oldest_age_seconds{service="order-checkout-service"} 12.5',
      ].join('\n'),
    );

    expect(scrape.startTimeSeconds).toBe(1766500000);
    expect(scrape.outboxPending).toBe(7);
    expect(scrape.outboxOldestSeconds).toBe(12.5);
  });

  it('reports missing or non-finite gauges as null', () => {
    const scrape = parseMetrics('commercelab_outbox_pending_rows NaN\n');

    expect(scrape.startTimeSeconds).toBeNull();
    expect(scrape.outboxPending).toBeNull();
    expect(scrape.outboxOldestSeconds).toBeNull();
  });

  it('reads the backlog the outbox relay reports', () => {
    const scrape = parseMetrics(
      [
        'commercelab_outbox_pending_rows{table="inventory.outbox_events"} 900',
        'commercelab_outbox_oldest_unpublished_seconds{table="inventory.outbox_events"} 3600',
      ].join('\n'),
    );

    expect(scrape).toMatchObject({ outboxPending: 900, outboxOldestSeconds: 3600 });
  });
});
