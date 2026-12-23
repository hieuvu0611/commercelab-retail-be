import { BadRequestException, ServiceUnavailableException, UnprocessableEntityException } from '@nestjs/common';
import { DatabaseService } from '../../../database/database.service';
import { AuditLogsService } from '../audit-logs.service';

type Query = { text: string; params: unknown[] };

function databaseWith(rows: Record<string, unknown>[], total: number) {
  const queries: Query[] = [];
  const database = new DatabaseService();
  const query = jest.spyOn(database, 'query').mockImplementation(async (text, params = []) => {
    queries.push({ text, params });
    const found = text.includes('count(*)') ? [{ total: String(total) }] : rows;
    return { rows: found, rowCount: found.length, command: 'SELECT', oid: 0, fields: [] };
  });
  return { queries, query, service: new AuditLogsService(database) };
}

function unreadableDatabase() {
  const database = new DatabaseService();
  jest.spyOn(database, 'query').mockRejectedValue(new Error('connection refused'));
  return new AuditLogsService(database);
}

function iamAnswers(status: number, body: unknown) {
  return jest.spyOn(global, 'fetch').mockResolvedValue(new Response(JSON.stringify(body), { status }));
}

const signIn = {
  id: '7',
  event: 'LOGIN_SUCCESS',
  actorUserId: '',
  targetUserId: 'user-lan',
  outcome: 'SUCCESS',
  reason: '',
  detail: {},
  at: '2026-12-01T08:00:00Z',
};

describe('AuditLogsService', () => {
  afterEach(() => {
    jest.restoreAllMocks();
    delete process.env.IAM_SERVICE_URL;
  });

  it('reads sign-in rows from IAM with the caller token and shows who each row is about', async () => {
    process.env.IAM_SERVICE_URL = 'http://iam.test';
    const fetchSpy = iamAnswers(200, { data: [signIn], metadata: { total: 30, page: 2, pageCount: 2, limit: 25 } });
    const { service, query } = databaseWith([], 0);

    const page = await service.listAuditLogs({ actorId: 'user-lan', page: '2' }, 'Bearer token-1');

    const [url, init] = fetchSpy.mock.calls[0];
    expect(String(url)).toBe('http://iam.test/api/v1/admin/audit-logs?page=2&limit=25&actorId=user-lan');
    expect(init?.headers).toEqual({ Authorization: 'Bearer token-1' });
    expect(init?.signal).toBeDefined();
    expect(page).toMatchObject({ total: 30, page: 2, pageCount: 2, limit: 25 });
    expect(page.items).toEqual([
      expect.objectContaining({ id: 'IAM-7', source: 'IAM', actorUserId: 'user-lan', targetId: 'user-lan' }),
    ]);
    expect(query).not.toHaveBeenCalled();
  });

  it.each([
    ['IAM refuses the request', () => iamAnswers(500, {})],
    ['IAM cannot be reached', () => jest.spyOn(global, 'fetch').mockRejectedValue(new TypeError('fetch failed'))],
  ])('answers 503 and invents nothing when %s', async (_name, arrange) => {
    arrange();
    const { service } = databaseWith([], 0);

    await expect(service.listAuditLogs({}, 'Bearer token-1')).rejects.toThrow(ServiceUnavailableException);
  });

  it('pages approval requests in the support database', async () => {
    const { service, queries } = databaseWith(
      [
        {
          id: 'APP-1',
          event: 'APPROVAL_APPROVED',
          actor_user_id: 'lead-binh',
          target_id: 'RMA-1',
          reason: 'called lan.nguyen@example.com on 0901234567',
          outcome: 'SUCCESS',
          at: new Date('2026-12-01T08:00:00Z'),
        },
      ],
      51,
    );

    const page = await service.listAuditLogs(
      { source: 'APPROVAL', event: 'APPROVAL_APPROVED', from: '2026-12-01T00:00:00Z', page: '3', limit: '10' },
      undefined,
    );

    expect(page).toMatchObject({ total: 51, page: 3, pageCount: 6, limit: 10 });
    expect(page.items[0]).toEqual({
      id: 'APP-1',
      source: 'APPROVAL',
      event: 'APPROVAL_APPROVED',
      actorUserId: 'lead-binh',
      targetId: 'RMA-1',
      outcome: 'SUCCESS',
      reason: 'called l***@example.com on ***67',
      detail: {},
      at: '2026-12-01T08:00:00.000Z',
    });
    const rows = queries.find((entry) => !entry.text.includes('count(*)'));
    expect(rows?.text).toContain('support.approval_requests');
    expect(rows?.params).toEqual(['', 'APPROVAL_APPROVED', '2026-12-01T00:00:00Z', null, 10, 20]);
  });

  it('reads return history from the support database', async () => {
    const { service, queries } = databaseWith([], 0);

    const page = await service.listAuditLogs({ source: 'RETURNS', actorId: 'staff-1' }, undefined);

    expect(page).toEqual({ items: [], total: 0, page: 1, pageCount: 0, limit: 25 });
    expect(queries.every((entry) => entry.text.includes('support.rma_timeline'))).toBe(true);
    expect(queries[0].params).toEqual(['staff-1', '', null, null]);
  });

  it('pages and filters the history of exception cases', async () => {
    const { service, queries } = databaseWith(
      [{ id: 'CASE-1-2', event: 'CASE_UPDATE', actor_user_id: 'lead-binh', target_id: 'CASE-1', reason: 'Called 0901234567', outcome: 'SUCCESS', at: new Date('2026-12-01T08:00:00Z') }],
      7,
    );

    const page = await service.listAuditLogs({ source: 'CASES', actorId: 'lead-binh', page: '2', limit: '5' }, undefined);

    expect(page).toMatchObject({ total: 7, page: 2, pageCount: 2, limit: 5 });
    expect(page.items[0]).toMatchObject({ id: 'CASE-1-2', source: 'CASES', event: 'CASE_UPDATE', targetId: 'CASE-1', outcome: 'SUCCESS' });
    expect(page.items[0].reason).not.toContain('0901234567');
    const rows = queries.find((entry) => !entry.text.includes('count(*)'));
    expect(rows?.text).toContain('support.exception_cases');
    expect(rows?.text).toContain('jsonb_array_elements(c.timeline_json) WITH ORDINALITY');
    expect(rows?.text).toContain('c.case_id DESC, t.position DESC');
    expect(rows?.params).toEqual(['lead-binh', '', null, null, 5, 5]);
  });

  it.each([
    ['APPROVAL', 'REJECTED', `CASE status WHEN 'REJECTED' THEN 'REJECTED' WHEN 'PENDING' THEN 'PENDING' ELSE 'SUCCESS' END AS outcome`],
    ['APPROVAL', 'PENDING', `CASE status WHEN 'REJECTED' THEN 'REJECTED' WHEN 'PENDING' THEN 'PENDING' ELSE 'SUCCESS' END AS outcome`],
    ['RETURNS', 'REJECTED', `WHEN status = 'REJECTED' THEN 'REJECTED'`],
    ['RETURNS', 'PENDING', `r.rma_id = rma_timeline.rma_id AND r.status = 'REQUESTED') THEN 'PENDING' ELSE 'SUCCESS' END AS outcome`],
    ['CASES', 'SUCCESS', `'SUCCESS' AS outcome`],
  ])('reports the outcome the %s row has (%s)', async (source, outcome, selected) => {
    const { service, queries } = databaseWith(
      [{ id: '1', event: 'E', actor_user_id: 'lead-binh', target_id: 'T', reason: '', outcome, at: new Date('2026-12-01T08:00:00Z') }],
      1,
    );

    const page = await service.listAuditLogs({ source }, undefined);

    expect(page.items[0].outcome).toBe(outcome);
    expect(queries.find((entry) => !entry.text.includes('count(*)'))?.text).toContain(selected);
  });

  it('answers 503 when the support database cannot be read', async () => {
    const service = unreadableDatabase();

    await expect(service.listAuditLogs({ source: 'RETURNS' }, undefined)).rejects.toThrow(ServiceUnavailableException);
  });

  it('rejects an unknown source', async () => {
    const { service } = databaseWith([], 0);

    await expect(service.listAuditLogs({ source: 'EXCEPTION_CASE' }, undefined)).rejects.toThrow(BadRequestException);
  });

  it.each([
    { page: '0' },
    { page: 'x' },
    { limit: '101' },
    { from: 'yesterday' },
    { to: '2026-12-01' },
  ])('rejects %p before reading any source', async (bad) => {
    const { service, query } = databaseWith([], 0);
    const fetchSpy = jest.spyOn(global, 'fetch');

    await expect(service.listAuditLogs(bad, 'Bearer token-1')).rejects.toThrow(UnprocessableEntityException);
    expect(query).not.toHaveBeenCalled();
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('masks personal data in IAM details and reasons', async () => {
    iamAnswers(200, {
      data: [{ ...signIn, reason: 'asked on 0901234567', detail: { email: 'lan.nguyen@example.com' } }],
      metadata: { total: 1, page: 1, pageCount: 1, limit: 25 },
    });
    const { service } = databaseWith([], 0);

    const page = await service.listAuditLogs({}, 'Bearer token-1');

    expect(page.items[0].reason).toBe('asked on ***67');
    expect(page.items[0].detail).toEqual({ email: 'l***@example.com' });
  });
});
