import { Server as HttpServer, createServer } from 'node:http';
import { AddressInfo, Server, createServer as createTcpServer } from 'node:net';
import { DEFAULT_TIMINGS, MonitorConfig } from '../monitor-config';
import { MonitorState } from '../monitor-state';
import { MonitorPoller } from '../monitor.poller';
import { LiveSnapshot } from '../monitoring.types';
import * as probes from '../probes';

jest.setTimeout(20000);

const listen = (server: Server, port = 0) =>
  new Promise<number>((resolve) => server.listen(port, '127.0.0.1', () => resolve((server.address() as AddressInfo).port)));

const close = (server: Server) =>
  new Promise<void>((resolve) => {
    (server as HttpServer).closeAllConnections?.();
    server.close(() => resolve());
  });

async function until(check: () => boolean): Promise<void> {
  const deadline = Date.now() + 5000;
  while (!check()) {
    if (Date.now() > deadline) throw new Error('condition not reached');
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
}

describe('MonitorPoller', () => {
  let healthFailures = 0;
  let metricsHang = false;
  let readyStatus = 200;
  let service: HttpServer;
  let dependency: Server;
  let poller: MonitorPoller;
  let state: MonitorState;
  let servicePort: number;
  let dependencyPort: number;

  const snapshot = (): LiveSnapshot => state.snapshot(Date.now());
  const incidents = () => snapshot().incidents;

  beforeEach(async () => {
    healthFailures = 0;
    metricsHang = false;
    readyStatus = 200;
    service = createServer((req, res) => {
      if (req.url === '/metrics') {
        if (!metricsHang) res.end('commercelab_outbox_pending_rows 4\n');
        return;
      }
      res.statusCode = healthFailures > 0 ? 503 : readyStatus;
      healthFailures -= 1;
      res.end();
    });
    dependency = createTcpServer((socket) => socket.destroy());
    servicePort = await listen(service);
    dependencyPort = await listen(dependency);
    const config: MonitorConfig = {
      services: [
        { id: 'api-gateway', url: `http://127.0.0.1:${servicePort}`, expectedInstances: 1 },
        { id: 'payment-service', url: null, expectedInstances: 1 },
      ],
      dependencies: [{ id: 'postgres', host: 'localhost', port: dependencyPort }],
      timings: { ...DEFAULT_TIMINGS, intervalMs: 60, confirmDelayMs: 20, healthTimeoutMs: 500, metricsTimeoutMs: 1000 },
    };
    state = new MonitorState(config.services, ['postgres'], Date.now());
    poller = new MonitorPoller(state, config);
    poller.onApplicationBootstrap();
    await until(() => snapshot().services[0].status === 'UP' && snapshot().dependencies[0].status === 'UP');
  });

  afterEach(async () => {
    poller.onModuleDestroy();
    await Promise.all([close(service), close(dependency)]);
  });

  it('leaves a service without a URL unknown and reads gauges from the rest', async () => {
    await until(() => snapshot().services[0].outboxPending === 4);

    expect(snapshot().services[1].status).toBe('UNKNOWN');
    expect(incidents()).toEqual([]);
  });

  it('opens DOWN when a service or dependency stops and resolves it when it returns', async () => {
    await Promise.all([close(service), close(dependency)]);
    await until(() => incidents().filter((i) => i.kind === 'DOWN' && !i.resolvedAt).length === 2);

    await Promise.all([listen(service, servicePort), listen(dependency, dependencyPort)]);
    await until(() => incidents().every((i) => i.resolvedAt !== null));

    expect(incidents().map((i) => i.target).sort()).toEqual(['api-gateway', 'postgres']);
  });

  it('does not report DOWN for a single failed health check', async () => {
    healthFailures = 1;
    await until(() => healthFailures < -2);

    expect(incidents()).toEqual([]);
  });

  it('keeps health checks running while metrics hang', async () => {
    metricsHang = true;
    await until(() => snapshot().services[0].outboxPending === null);
    healthFailures = 1000;

    await until(() => snapshot().services[0].status === 'DOWN');
  });

  it('stops probing after shutdown', async () => {
    poller.onModuleDestroy();
    await close(service);
    await new Promise((resolve) => setTimeout(resolve, 250));

    expect(snapshot().services[0].status).toBe('UP');
  });

  it('reports a service that is alive but not ready as down', async () => {
    readyStatus = 503;

    await until(() => snapshot().services[0].status === 'DOWN');
  });
});

describe('MonitorPoller with several instances behind one name', () => {
  it('probes every address and notices the one that disappears', async () => {
    const service = createServer((_req, res) => res.end());
    const port = await listen(service);
    let addresses = ['127.0.0.1', 'localhost'];
    const resolve = jest.spyOn(probes, 'resolveAddresses').mockImplementation(async () => addresses);
    const config: MonitorConfig = {
      services: [{ id: 'api-gateway', url: `http://api-gateway:${port}`, expectedInstances: 2 }],
      dependencies: [],
      timings: { ...DEFAULT_TIMINGS, intervalMs: 30, confirmDelayMs: 10 },
    };
    const state = new MonitorState(config.services, [], Date.now());
    const poller = new MonitorPoller(state, config);
    poller.onApplicationBootstrap();

    await until(() => state.snapshot(Date.now()).services[0].instancesReady === 2);
    addresses = ['127.0.0.1'];
    await until(() => state.snapshot(Date.now()).services[0].instancesReady === 1);

    expect(state.snapshot(Date.now()).services[0].status).toBe('UP');
    expect(state.snapshot(Date.now()).incidents[0]).toMatchObject({ target: 'api-gateway replica', resolvedAt: null });
    poller.onModuleDestroy();
    resolve.mockRestore();
    await close(service);
  });
});
