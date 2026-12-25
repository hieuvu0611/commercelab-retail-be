import { ExecutionContext, UnauthorizedException } from '@nestjs/common';
import * as jwt from 'jsonwebtoken';
import { JwtAuthGuard, validateAuthSecrets } from '../jwt-auth.guard';

const CURRENT_JWT = 'c'.repeat(32);
const PREVIOUS_JWT = 'p'.repeat(32);
const CURRENT_TOKEN = 'i'.repeat(32);
const PREVIOUS_TOKEN = 'j'.repeat(32);
const NAMES = [
  'APP_ENV',
  'JWT_ACCESS_SECRET',
  'JWT_ACCESS_SECRET_PREVIOUS',
  'INTERNAL_SERVICE_TOKEN',
  'INTERNAL_SERVICE_TOKEN_PREVIOUS',
];

function contextWith(headers: Record<string, string>): ExecutionContext {
  return {
    switchToHttp: () => ({ getRequest: () => ({ headers }) }),
  } as unknown as ExecutionContext;
}

function bearer(secret: string, expiresIn = 60): ExecutionContext {
  const token = jwt.sign({ userId: 'u1' }, secret, { expiresIn });
  return contextWith({ authorization: `Bearer ${token}` });
}

describe('secret rotation in JwtAuthGuard', () => {
  const saved = new Map(NAMES.map((name) => [name, process.env[name]]));
  const guard = new JwtAuthGuard();

  beforeEach(() => {
    process.env.APP_ENV = 'production';
    process.env.JWT_ACCESS_SECRET = CURRENT_JWT;
    process.env.JWT_ACCESS_SECRET_PREVIOUS = PREVIOUS_JWT;
    process.env.INTERNAL_SERVICE_TOKEN = CURRENT_TOKEN;
    process.env.INTERNAL_SERVICE_TOKEN_PREVIOUS = PREVIOUS_TOKEN;
  });

  afterAll(() => {
    for (const [name, value] of saved) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
  });

  it('accepts access tokens signed with either secret', () => {
    expect(guard.canActivate(bearer(CURRENT_JWT))).toBe(true);
    expect(guard.canActivate(bearer(PREVIOUS_JWT))).toBe(true);
    expect(() => guard.canActivate(bearer('x'.repeat(32)))).toThrow(UnauthorizedException);
  });

  it('keeps refusing an expired token signed with the previous secret', () => {
    expect(() => guard.canActivate(bearer(PREVIOUS_JWT, -60))).toThrow('Token expired');
  });

  it('accepts either internal token and forgets the previous one once removed', () => {
    expect(guard.canActivate(contextWith({ 'x-internal-token': CURRENT_TOKEN }))).toBe(true);
    expect(guard.canActivate(contextWith({ 'x-internal-token': PREVIOUS_TOKEN }))).toBe(true);
    delete process.env.INTERNAL_SERVICE_TOKEN_PREVIOUS;
    expect(() => guard.canActivate(contextWith({ 'x-internal-token': PREVIOUS_TOKEN }))).toThrow(
      UnauthorizedException,
    );
  });

  it('refuses a short previous secret at start-up', () => {
    process.env.JWT_ACCESS_SECRET_PREVIOUS = 'short';
    expect(() => validateAuthSecrets()).toThrow('JWT_ACCESS_SECRET_PREVIOUS');
  });
});
