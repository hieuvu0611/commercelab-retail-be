import { readMonitorConfig } from '../monitor-config';

describe('readMonitorConfig', () => {
  it('lists the nine services and leaves those without a URL unconfigured', () => {
    const config = readMonitorConfig({ API_GATEWAY_URL: 'http://api-gateway:8080/' });

    expect(config.services.map((s) => s.id)).toEqual([
      'api-gateway',
      'iam-auth-service',
      'catalog-pricing-service',
      'inventory-warehouse-service',
      'order-checkout-service',
      'payment-service',
      'fulfillment-shipping-service',
      'ledger-reconciliation-service',
      'notification-service',
    ]);
    expect(config.services[0].url).toBe('http://api-gateway:8080');
    expect(config.services[1].url).toBeNull();
  });

  it('expects one instance unless told otherwise', () => {
    const { services } = readMonitorConfig({ MONITOR_EXPECTED_INSTANCES: 'api-gateway=2, order-checkout-service=3' });

    expect(services.map((s) => s.expectedInstances)).toEqual([2, 1, 1, 1, 3, 1, 1, 1, 1]);
  });

  it.each(['api-gateway', 'api-gateway=0', 'gateway=2'])('refuses the expected instances entry %s', (entry) => {
    expect(() => readMonitorConfig({ MONITOR_EXPECTED_INSTANCES: entry })).toThrow('MONITOR_EXPECTED_INSTANCES');
  });

  it('defaults dependencies to their Compose addresses', () => {
    expect(readMonitorConfig({}).dependencies).toEqual([
      { id: 'postgres', host: 'postgres', port: 5432 },
      { id: 'redis', host: 'redis', port: 6379 },
      { id: 'mongodb', host: 'mongodb', port: 27017 },
      { id: 'redpanda', host: 'redpanda', port: 9092 },
      { id: 'opensearch', host: 'opensearch', port: 9200 },
      { id: 'clickhouse', host: 'clickhouse', port: 8123 },
      { id: 'object-storage', host: 'object-storage', port: 9000 },
    ]);
  });

  it('overrides dependencies by id and ignores malformed or unknown entries', () => {
    const config = readMonitorConfig({
      MONITOR_DEPENDENCIES: 'postgres=localhost:15432, redis=nope, mongodb=host:70000, other=host:1,',
    });

    expect(config.dependencies.slice(0, 3)).toEqual([
      { id: 'postgres', host: 'localhost', port: 15432 },
      { id: 'redis', host: 'redis', port: 6379 },
      { id: 'mongodb', host: 'mongodb', port: 27017 },
    ]);
    expect(config.dependencies).toHaveLength(7);
  });
});
