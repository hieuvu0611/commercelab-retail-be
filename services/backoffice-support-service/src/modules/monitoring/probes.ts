import { lookup, resolve4 } from 'node:dns';
import { get } from 'node:http';
import { LookupFunction, connect, isIP } from 'node:net';

export interface ProbeResponse {
  status: number;
  body: string;
}

const MAX_BODY_BYTES = 4 * 1024 * 1024;

const resolveHost: LookupFunction = (hostname, options, callback) => {
  if (hostname === 'localhost' || isIP(hostname)) {
    lookup(hostname, options, callback);
    return;
  }
  resolve4(hostname, (error, addresses) => {
    if (error) {
      callback(error, '', 4);
    } else if (options.all) {
      callback(null, addresses.map((address) => ({ address, family: 4 })));
    } else {
      callback(null, addresses[0], 4);
    }
  });
};

export function resolveAddresses(hostname: string): Promise<string[]> {
  if (hostname === 'localhost' || isIP(hostname)) return Promise.resolve([hostname]);
  return new Promise((resolve, reject) => {
    resolve4(hostname, (error, addresses) => (error ? reject(error) : resolve([...addresses].sort())));
  });
}

async function withDeadline<T>(
  timeoutMs: number,
  shutdown: AbortSignal,
  run: (signal: AbortSignal) => Promise<T>,
): Promise<T> {
  shutdown.throwIfAborted();
  const probe = new AbortController();
  const abort = () => probe.abort();
  const timer = setTimeout(abort, timeoutMs);
  shutdown.addEventListener('abort', abort, { once: true });
  try {
    return await run(probe.signal);
  } finally {
    clearTimeout(timer);
    shutdown.removeEventListener('abort', abort);
  }
}

function requestOnce(url: string, signal: AbortSignal): Promise<ProbeResponse> {
  return new Promise((resolve, reject) => {
    const request = get(url, { agent: false, lookup: resolveHost, signal }, (response) => {
      const chunks: Buffer[] = [];
      let size = 0;
      response.on('data', (chunk: Buffer) => {
        size += chunk.length;
        if (size > MAX_BODY_BYTES) request.destroy(new Error('Response too large'));
        chunks.push(chunk);
      });
      response.on('end', () => resolve({ status: response.statusCode ?? 0, body: Buffer.concat(chunks).toString('utf8') }));
      response.on('error', reject);
    });
    request.on('error', reject);
  });
}

function connectOnce(host: string, port: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const socket = connect({ host, port, lookup: resolveHost });
    const abort = () => socket.destroy(new Error('Connection timed out'));
    signal.addEventListener('abort', abort, { once: true });
    socket.once('connect', () => {
      resolve();
      socket.destroy();
    });
    socket.once('error', reject);
  });
}

export function httpGet(url: string, timeoutMs: number, shutdown: AbortSignal): Promise<ProbeResponse> {
  return withDeadline(timeoutMs, shutdown, (signal) => requestOnce(url, signal));
}

export function tcpConnect(host: string, port: number, timeoutMs: number, shutdown: AbortSignal): Promise<void> {
  return withDeadline(timeoutMs, shutdown, (signal) => connectOnce(host, port, signal));
}
