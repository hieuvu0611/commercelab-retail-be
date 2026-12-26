import { Inject, Injectable, OnApplicationBootstrap, OnModuleDestroy } from '@nestjs/common';
import { setMaxListeners } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import { Scrape, parseMetrics } from './metrics-parser';
import { MONITOR_CONFIG, MonitorConfig } from './monitor-config';
import { MonitorState } from './monitor-state';
import { httpGet, resolveAddresses, tcpConnect } from './probes';

@Injectable()
export class MonitorPoller implements OnApplicationBootstrap, OnModuleDestroy {
  private readonly shutdown = new AbortController();
  private timers: NodeJS.Timeout[] = [];

  constructor(
    private readonly state: MonitorState,
    @Inject(MONITOR_CONFIG) private readonly config: MonitorConfig,
  ) {}

  onApplicationBootstrap(): void {
    const { timings } = this.config;
    setMaxListeners(0, this.shutdown.signal);
    for (const { id, url } of this.config.services) {
      if (!url) continue;
      this.every(() => this.checkReadiness(id, url));
      this.every(() => this.scrapeMetrics(id, url));
    }
    for (const { id, host, port } of this.config.dependencies) {
      this.every(() =>
        this.checkHealth(id, () =>
          tcpConnect(host, port, timings.tcpTimeoutMs, this.shutdown.signal).then(
            () => true,
            () => false,
          ),
        ),
      );
    }
  }

  onModuleDestroy(): void {
    this.shutdown.abort();
    this.timers.forEach(clearInterval);
    this.timers = [];
  }

  private every(task: () => Promise<void>): void {
    let busy = false;
    const run = async () => {
      if (busy) return;
      busy = true;
      try {
        await task();
      } catch (error) {
        if (!this.shutdown.signal.aborted) console.error('[monitoring] poll failed', error);
      } finally {
        busy = false;
      }
    };
    this.timers.push(setInterval(run, this.config.timings.intervalMs).unref());
    void run();
  }

  private async instanceUrls(url: string): Promise<string[]> {
    const { protocol, hostname, port } = new URL(url);
    const addresses = await resolveAddresses(hostname).catch((): string[] => []);
    return addresses.map((address) => `${protocol}//${address}${port ? `:${port}` : ''}`);
  }

  private async isReady(instanceUrl: string): Promise<boolean> {
    try {
      const { status } = await httpGet(`${instanceUrl}/ready`, this.config.timings.healthTimeoutMs, this.shutdown.signal);
      return status >= 200 && status < 300;
    } catch {
      return false;
    }
  }

  private async countReady(url: string): Promise<number> {
    const results = await Promise.all((await this.instanceUrls(url)).map((instanceUrl) => this.isReady(instanceUrl)));
    return results.filter(Boolean).length;
  }

  private async checkReadiness(id: string, url: string): Promise<void> {
    const startedAt = Date.now();
    let ready = await this.countReady(url);
    if (ready < this.state.expectedInstances(id)) {
      await this.confirmDelay();
      ready = Math.max(ready, await this.countReady(url));
    }
    if (this.shutdown.signal.aborted) return;
    this.state.setReadyInstances(id, ready, ready > 0 ? Date.now() : startedAt);
  }

  private async confirmDelay(): Promise<void> {
    await delay(this.config.timings.confirmDelayMs, undefined, { signal: this.shutdown.signal, ref: false });
  }

  private async checkHealth(id: string, probe: () => Promise<boolean>): Promise<void> {
    const startedAt = Date.now();
    let healthy = await probe();
    if (!healthy) {
      await this.confirmDelay();
      healthy = await probe();
    }
    if (this.shutdown.signal.aborted) return;
    this.state.setStatus(id, healthy ? 'UP' : 'DOWN', healthy ? Date.now() : startedAt);
  }

  private async scrapeMetrics(id: string, url: string): Promise<void> {
    const startedAt = Date.now();
    const scrapes = await Promise.all(
      (await this.instanceUrls(url)).map(async (instanceUrl) => [instanceUrl, await this.scrape(instanceUrl)] as const),
    );
    if (this.shutdown.signal.aborted) return;
    this.state.applyScrapes(id, new Map(scrapes), startedAt);
  }

  private async scrape(instanceUrl: string): Promise<Scrape | null> {
    const { metricsTimeoutMs } = this.config.timings;
    const response = await httpGet(`${instanceUrl}/metrics`, metricsTimeoutMs, this.shutdown.signal).catch(() => null);
    return response?.status === 200 ? parseMetrics(response.body) : null;
  }
}
