import { hostname, networkInterfaces } from 'node:os';
import { NextFunction, Request, Response } from 'express';

export const SERVED_BY_HEADER = 'X-Served-By';
export const INSTANCE_PATH = '/instance';

function firstAddress(): string {
  for (const addresses of Object.values(networkInterfaces())) {
    const found = addresses?.find((address) => address.family === 'IPv4' && !address.internal);
    if (found) return found.address;
  }
  return 'unknown';
}

export function instanceIdentity(env: NodeJS.ProcessEnv = process.env) {
  const identity = {
    service: env.SERVICE_NAME || 'backoffice-support-service',
    instance: hostname(),
    address: `${firstAddress()}:${env.BACKOFFICE_SUPPORT_PORT || '8088'}`,
    version: env.APP_VERSION || 'unknown',
    startedAt: new Date().toISOString(),
  };
  const header = `service=${identity.service}; instance=${identity.instance}; address=${identity.address}; version=${identity.version}`;
  return (req: Request, res: Response, next: NextFunction): void => {
    if (req.method === 'GET' && req.path === INSTANCE_PATH) {
      res.json(identity);
      return;
    }
    if (env.EXPOSE_INSTANCE_HEADERS === 'true') res.append(SERVED_BY_HEADER, header);
    next();
  };
}
