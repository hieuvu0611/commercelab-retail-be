import { Controller, Get, INestApplication } from '@nestjs/common';
import { Test } from '@nestjs/testing';
import { corsOptions } from '../cors';

@Controller('probe')
class ProbeController {
  @Get()
  read(): string {
    return 'ok';
  }
}

async function answer(env: NodeJS.ProcessEnv, origin: string, method: 'GET' | 'OPTIONS') {
  const module = await Test.createTestingModule({ controllers: [ProbeController] }).compile();
  const app: INestApplication = module.createNestApplication();
  app.enableCors(corsOptions(env));
  await app.listen(0, '127.0.0.1');
  try {
    const headers: Record<string, string> = method === 'OPTIONS' ? { Origin: origin, 'Access-Control-Request-Method': 'GET' } : { Origin: origin };
    return await fetch(`${await app.getUrl()}/probe`, { method, headers });
  } finally {
    await app.close();
  }
}

describe('corsOptions', () => {
  const listed = { CORS_ALLOWED_ORIGINS: 'http://localhost:3000, http://localhost:3100', APP_ENV: 'production' };

  it.each([
    ['echoes a listed origin', listed, 'http://localhost:3100', 'http://localhost:3100'],
    ['gives an unlisted origin nothing', listed, 'http://evil.test', null],
    ['allows any origin when unset in dev', { APP_ENV: 'dev' }, 'http://evil.test', '*'],
    ['allows any origin when unset in staging', { APP_ENV: 'staging' }, 'http://evil.test', '*'],
    ['allows none when unset in production', { APP_ENV: 'production' }, 'http://evil.test', null],
    ['allows none when unset without environment', {}, 'http://evil.test', null],
  ])('%s', async (_name, env, origin, allowed) => {
    for (const [method, status] of [['GET', 200], ['OPTIONS', 204]] as const) {
      const response = await answer(env, origin, method);
      expect(response.status).toBe(status);
      expect(response.headers.get('access-control-allow-origin')).toBe(allowed);
    }
  });

  it('tells caches the answer depends on the origin', async () => {
    const response = await answer(listed, 'http://localhost:3000', 'GET');
    expect(response.headers.get('vary')).toContain('Origin');
  });
});
