import { BadGatewayException, BadRequestException, ForbiddenException, Injectable } from '@nestjs/common';
import { resolveInternalServiceToken } from '../../common/guards/jwt-auth.guard';
import { readMonitorConfig } from '../monitoring/monitor-config';
import { resolveAddresses } from '../monitoring/probes';
import { FAULT_SERVICES } from './parameters';

export interface FaultCommand {
  service: string;
  kind: string;
  magnitude?: number;
  durationSeconds?: number;
  instance?: string;
}

export interface FaultInstance {
  instance: string;
  startedAt: string;
  heldBytes: number;
  cpuSeconds: number;
  residentBytes: number;
  memoryLimitBytes: number;
  cpuLimitCores: number;
}

const FAULT_PATH = '/internal/faults';
const TIMEOUT_MS = 3000;
const KINDS = ['memory', 'cpu', 'latency', 'errors', 'crash', 'reset'];

@Injectable()
export class FaultControlService {
  async instances(service: string): Promise<FaultInstance[]> {
    const urls = await this.instanceUrls(service);
    return this.reached(
      service,
      urls.map(async ({ instance, url }) => ({ ...(await this.call(url)), instance }) as FaultInstance),
    );
  }

  async apply(command: FaultCommand): Promise<{ instances: string[] }> {
    const { service, kind, magnitude = 1, durationSeconds = 1, instance } = command;
    if (!KINDS.includes(kind)) throw new BadRequestException(`kind must be one of ${KINDS.join(', ')}`);
    const urls = (await this.instanceUrls(service)).filter((target) => !instance || target.instance === instance);
    if (urls.length === 0) throw new BadRequestException(`${service} has no instance ${instance}`);
    const instances = await this.reached(
      service,
      urls.map(async (target) => {
        await this.call(target.url, { kind, magnitude, durationSeconds });
        return target.instance;
      }),
    );
    return { instances };
  }

  private async instanceUrls(service: string): Promise<Array<{ instance: string; url: string }>> {
    if (!(FAULT_SERVICES as readonly string[]).includes(service)) {
      throw new BadRequestException(`service must be one of ${FAULT_SERVICES.join(', ')}`);
    }
    const base = readMonitorConfig(process.env).services.find(({ id }) => id === service)?.url;
    if (!base) throw new BadRequestException(`no address is configured for ${service}`);
    const { protocol, hostname, port } = new URL(base);
    const addresses = await resolveAddresses(hostname).catch((): string[] => []);
    if (addresses.length === 0) throw new BadGatewayException(`${service} does not resolve to any instance`);
    return addresses.map((instance) => ({ instance, url: `${protocol}//${instance}:${port}${FAULT_PATH}` }));
  }

  private async reached<T>(service: string, calls: Array<Promise<T>>): Promise<T[]> {
    try {
      return await Promise.all(calls);
    } catch (error) {
      if (error instanceof ForbiddenException) throw error;
      throw new BadGatewayException(`an instance of ${service} did not answer: ${(error as Error).message}`);
    }
  }

  private async call(url: string, command?: object): Promise<Record<string, unknown>> {
    const response = await fetch(url, {
      method: command ? 'POST' : 'GET',
      headers: { 'Content-Type': 'application/json', 'X-Internal-Token': resolveInternalServiceToken() },
      body: command ? JSON.stringify(command) : undefined,
      signal: AbortSignal.timeout(TIMEOUT_MS),
    });
    if (response.status === 404) {
      throw new ForbiddenException({ code: 'FAULTS_DISABLED', message: 'Fault injection is not enabled on this service' });
    }
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    return (await response.json()) as Record<string, unknown>;
  }
}
