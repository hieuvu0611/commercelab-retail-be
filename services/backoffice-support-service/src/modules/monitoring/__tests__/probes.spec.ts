import { getEventListeners } from 'node:events';
import { createServer } from 'node:http';
import { AddressInfo } from 'node:net';
import { httpGet, tcpConnect } from '../probes';

describe('probes', () => {
  const server = createServer((req, res) => {
    if (req.url !== '/hang') res.end('ok');
  });
  let port: number;

  const url = (path: string) => `http://127.0.0.1:${port}${path}`;

  beforeAll(async () => {
    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
    port = (server.address() as AddressInfo).port;
  });

  afterAll(async () => {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  });

  it('gives up on a server that never answers', async () => {
    const startedAt = Date.now();

    await expect(httpGet(url('/hang'), 100, new AbortController().signal)).rejects.toThrow();

    expect(Date.now() - startedAt).toBeLessThan(1000);
  });

  it('abandons an in-flight request on shutdown and refuses new ones', async () => {
    const shutdown = new AbortController();
    const inFlight = httpGet(url('/hang'), 10000, shutdown.signal);

    shutdown.abort();

    await expect(inFlight).rejects.toThrow();
    await expect(httpGet(url('/health'), 10000, shutdown.signal)).rejects.toThrow();
    await expect(tcpConnect('127.0.0.1', port, 10000, shutdown.signal)).rejects.toThrow();
  });

  it('leaves no listener on the shutdown signal after probes settle', async () => {
    const { signal } = new AbortController();

    for (let i = 0; i < 25; i += 1) {
      await httpGet(url('/health'), 1000, signal);
      await tcpConnect('127.0.0.1', port, 1000, signal);
    }
    await expect(httpGet(url('/hang'), 20, signal)).rejects.toThrow();

    expect(getEventListeners(signal, 'abort')).toHaveLength(0);
  });
});
