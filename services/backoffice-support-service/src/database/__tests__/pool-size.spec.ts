import { maxConnections } from '../pool-size';

describe('database pool size', () => {
  afterEach(() => {
    delete process.env.DB_MAX_CONNS;
  });

  it('defaults to three and follows DB_MAX_CONNS', () => {
    expect(maxConnections()).toBe(3);
    process.env.DB_MAX_CONNS = '9';
    expect(maxConnections()).toBe(9);
  });

  it('rejects an unusable size', () => {
    for (const value of ['1', '201', 'many']) {
      process.env.DB_MAX_CONNS = value;
      expect(() => maxConnections()).toThrow('DB_MAX_CONNS');
    }
  });
});
