import { DatabaseService } from '../database.service';

describe('DatabaseService', () => {
  let service: DatabaseService;

  beforeEach(() => {
    service = new DatabaseService();
  });

  afterEach(async () => {
    await service.onModuleDestroy();
  });

  it('initializes a pool on module init and destroys on module destroy', async () => {
    service.onModuleInit();
    const pool = service.getPool();
    expect(pool).toBeDefined();

    await service.onModuleDestroy();
    expect(service.getPool()).toBeNull();
  });

  it('returns false for ping when database is not reachable', async () => {
    process.env.DATABASE_URL_SUPPORT = 'postgres://invalid:invalid@localhost:9999/invalid';
    service.onModuleInit();
    const ok = await service.ping();
    expect(ok).toBe(false);
  });

  it('limits running statements and lock waits on the pool', async () => {
    delete process.env.DB_STATEMENT_TIMEOUT;
    delete process.env.DB_LOCK_TIMEOUT;
    service.onModuleInit();
    expect(service.getPool()).toHaveProperty('options.statement_timeout', 15000);
    expect(service.getPool()).toHaveProperty('options.lock_timeout', 2000);
    await service.onModuleDestroy();

    process.env.DB_STATEMENT_TIMEOUT = '1m';
    process.env.DB_LOCK_TIMEOUT = '500ms';
    service.onModuleInit();
    expect(service.getPool()).toHaveProperty('options.statement_timeout', 60000);
    expect(service.getPool()).toHaveProperty('options.lock_timeout', 500);
    delete process.env.DB_STATEMENT_TIMEOUT;
    delete process.env.DB_LOCK_TIMEOUT;
  });

  it.each(['0s', '-1s', '10', 'soon'])('refuses the query limit %s', (value) => {
    process.env.DB_LOCK_TIMEOUT = value;
    try {
      expect(() => service.onModuleInit()).toThrow('DB_LOCK_TIMEOUT');
    } finally {
      delete process.env.DB_LOCK_TIMEOUT;
    }
  });
});
