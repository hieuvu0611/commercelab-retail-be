import { CorsOptions } from '@nestjs/common/interfaces/external/cors-options.interface';

const OPEN_ENVIRONMENTS = ['dev', 'staging'];

export function corsOptions(env: NodeJS.ProcessEnv): CorsOptions {
  const allowed = (env.CORS_ALLOWED_ORIGINS ?? '')
    .split(',')
    .map((origin) => origin.trim())
    .filter(Boolean);
  if (allowed.length > 0) return { origin: allowed };
  return { origin: OPEN_ENVIRONMENTS.includes(env.APP_ENV ?? '') ? '*' : [] };
}
