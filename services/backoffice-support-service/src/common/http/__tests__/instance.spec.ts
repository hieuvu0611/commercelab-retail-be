import { instanceIdentity } from '../instance';

const call = (env: NodeJS.ProcessEnv, path: string) => {
  const res = { json: jest.fn(), append: jest.fn() };
  const next = jest.fn();
  instanceIdentity(env)({ method: 'GET', path } as never, res as never, next);
  return { res, next };
};

describe('instance identity', () => {
  it('names the instance and version on every response when switched on', () => {
    const { res, next } = call({ EXPOSE_INSTANCE_HEADERS: 'true', APP_VERSION: 'v7' }, '/api/v1/x');

    expect(res.append).toHaveBeenCalledWith('X-Served-By', expect.stringContaining('version=v7'));
    expect(next).toHaveBeenCalled();
  });

  it('keeps addresses private by default', () => {
    expect(call({}, '/api/v1/x').res.append).not.toHaveBeenCalled();
  });

  it('describes the running build on /instance', () => {
    const { res, next } = call({ APP_VERSION: 'v7' }, '/instance');

    expect(res.json).toHaveBeenCalledWith(expect.objectContaining({ version: 'v7', service: 'backoffice-support-service' }));
    expect(next).not.toHaveBeenCalled();
  });
});
