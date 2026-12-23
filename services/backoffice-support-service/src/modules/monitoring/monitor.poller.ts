import { Inject, Injectable, OnApplicationBootstrap, OnModuleDestroy } from '@nestjs/common';
import { setMaxListeners } from 'node:events';
import { setTimeout as delay } from 'node:timers/promises';
import { parseMetrics } from './metrics-parser';
import { MONITOR_CONFIG, MonitorConfig } from './monitor-config';
import { MonitorState } from './monitor-state';
import { httpGet, tcpConnect } from './probes';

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
      this.every(() => this.checkHealth(id, () => this.isHealthy(url)));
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

  private async isHealthy(url: string): Promise<boolean> {
    try {
      const { status } = await httpGet(`${url}/health`, this.config.timings.healthTimeoutMs, this.shutdown.signal);
      return status >= 200 && status < 300;
    } catch {
      return false;
    }
  }

  private async checkHealth(id: string, probe: () => Promise<boolean>): Promise<void> {
    const startedAt = Date.now();
    let healthy = await probe();
    if (!healthy) {
      await delay(this.config.timings.confirmDelayMs, undefined, { signal: this.shutdown.signal, ref: false });
      healthy = await probe();
    }
    if (this.shutdown.signal.aborted) return;
    this.state.setStatus(id, healthy ? 'UP' : 'DOWN', healthy ? Date.now() : startedAt);
  }

  private async scrapeMetrics(id: string, url: string): Promise<void> {
    const startedAt = Date.now();
    const response = await httpGet(`${url}/metrics`, this.config.timings.metricsTimeoutMs, this.shutdown.signal).catch(
      () => null,
    );
    if (this.shutdown.signal.aborted) return;
    if (response?.status === 200) {
      this.state.applyScrape(id, parseMetrics(response.body), startedAt);
    } else {
      this.state.failScrape(id, startedAt);
    }
  }
}
