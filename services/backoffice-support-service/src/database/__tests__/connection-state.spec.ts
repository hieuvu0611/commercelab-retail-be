import { DatabaseService } from '../database.service';

describe('last known database connection', () => {
  it('starts one background ping at a time and never waits for it', () => {
    const service = new DatabaseService();
    const ping = jest.spyOn(service, 'ping').mockReturnValue(new Promise<boolean>(() => undefined));
    service.refreshConnectionState();
    service.refreshConnectionState();
    expect(ping).toHaveBeenCalledTimes(1);
    expect(service.lastKnownConnected()).toBe(false);
  });
});
