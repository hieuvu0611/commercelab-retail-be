import { ServiceUnavailableException } from '@nestjs/common';

export class Readiness {
  private draining = false;

  drain(): void {
    this.draining = true;
  }

  async check(ping: () => Promise<boolean>, timeoutMs: number): Promise<{ postgres: string }> {
    if (this.draining) {
      throw new ServiceUnavailableException({ message: 'The service is shutting down', code: 'SHUTTING_DOWN', expose: true });
    }
    let timer: NodeJS.Timeout | undefined;
    const expired = new Promise<boolean>((resolve) => {
      timer = setTimeout(() => resolve(false), timeoutMs);
    });
    try {
      if (!(await Promise.race([ping(), expired]))) {
        throw new ServiceUnavailableException({ message: 'A required dependency is unavailable', code: 'DEPENDENCY_UNAVAILABLE', expose: true });
      }
      return { postgres: 'ok' };
    } finally {
      clearTimeout(timer);
    }
  }
}

export const readiness = new Readiness();
export const READINESS_TIMEOUT_MS = 2000;
