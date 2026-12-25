import { ServiceUnavailableException } from '@nestjs/common';
import { Readiness } from '../readiness';

describe('readiness', () => {
  it('is ready while the database answers', async () => {
    const readiness = new Readiness();
    await expect(readiness.check(async () => true, 50)).resolves.toEqual({ postgres: 'ok' });
  });

  it('is not ready when the database fails, hangs or the process drains', async () => {
    const readiness = new Readiness();
    const failures = [async () => false, () => new Promise<boolean>(() => undefined)];
    for (const ping of failures) {
      await expect(readiness.check(ping, 20)).rejects.toBeInstanceOf(ServiceUnavailableException);
    }
    readiness.drain();
    await expect(readiness.check(async () => true, 20)).rejects.toBeInstanceOf(ServiceUnavailableException);
  });
});
