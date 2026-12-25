import { ArgumentsHost, Logger } from '@nestjs/common';
import { ApiExceptionFilter } from '../api-exception.filter';

function answer(exception: unknown) {
  const response = { headersSent: false, status: jest.fn().mockReturnThis(), json: jest.fn() };
  const host = {
    switchToHttp: () => ({ getRequest: () => ({ headers: {} }), getResponse: () => response }),
  } as unknown as ArgumentsHost;
  new ApiExceptionFilter().catch(exception, host);
  return { status: response.status.mock.calls[0][0], body: response.json.mock.calls[0][0] };
}

describe('ApiExceptionFilter', () => {
  beforeAll(() => jest.spyOn(Logger.prototype, 'error').mockImplementation(() => undefined));
  afterAll(() => jest.restoreAllMocks());

  it.each(['57014', '55P03'])('answers 503 when the database cancels with %s', (code) => {
    const error = Object.assign(new Error('canceling statement'), { code });
    expect(answer(error)).toMatchObject({ status: 503, body: { code: 'SERVICE_UNAVAILABLE', message: 'Service unavailable' } });
  });

  it('keeps other database failures at 500', () => {
    expect(answer(Object.assign(new Error('duplicate key'), { code: '23505' }))).toMatchObject({ status: 500 });
  });
});
