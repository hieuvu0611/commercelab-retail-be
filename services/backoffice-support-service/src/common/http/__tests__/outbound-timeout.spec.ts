import { outboundSignal, outboundTimeoutMs } from '../outbound-timeout';

describe('outbound timeout', () => {
  afterEach(() => {
    delete process.env.OUTBOUND_TIMEOUT_MS;
  });

  it('defaults to ten seconds and follows the environment', () => {
    expect(outboundTimeoutMs()).toBe(10000);
    process.env.OUTBOUND_TIMEOUT_MS = '250';
    expect(outboundTimeoutMs()).toBe(250);
  });

  it('rejects a value that is not a positive whole number', () => {
    for (const value of ['0', '-1', 'soon', '1.5']) {
      process.env.OUTBOUND_TIMEOUT_MS = value;
      expect(() => outboundTimeoutMs()).toThrow('OUTBOUND_TIMEOUT_MS');
    }
  });

  it('aborts after the timeout', async () => {
    process.env.OUTBOUND_TIMEOUT_MS = '10';
    const signal = outboundSignal();
    await new Promise((resolve) => setTimeout(resolve, 40));
    expect(signal.aborted).toBe(true);
  });
});
