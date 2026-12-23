import { ConflictException } from '@nestjs/common';
import { DatabaseService } from '../../../database/database.service';
import { MakerCheckerPolicyService } from '../maker-checker.guard';

const onPostgres = process.env.DATABASE_URL_SUPPORT ? describe : describe.skip;

onPostgres('approval binding against Postgres', () => {
  const run = `IT-${Date.now()}`;
  let database: DatabaseService;
  let approvals: MakerCheckerPolicyService;

  beforeAll(() => {
    database = new DatabaseService();
    database.onModuleInit();
    approvals = new MakerCheckerPolicyService(database);
  });

  afterAll(async () => {
    await database.query('DELETE FROM support.approval_requests WHERE reference_id LIKE $1', [`${run}%`]);
    await database.onModuleDestroy();
  });

  const request = (referenceId: string, amountVnd: number) =>
    approvals.createApprovalRequest({
      requestType: 'RETURN_REFUND', referenceId, amountVnd, makerUserId: 'maker', reason: 'r',
    });

  it('keeps one request when two arrive at once', async () => {
    const referenceId = `${run}-RACE`;
    const results = await Promise.allSettled([request(referenceId, 600_000), request(referenceId, 600_000)]);

    const refused = results.filter((result): result is PromiseRejectedResult => result.status === 'rejected');
    expect(refused).toHaveLength(1);
    expect(refused[0].reason).toBeInstanceOf(ConflictException);
  });

  it('supersedes an old amount and executes an approval once', async () => {
    const referenceId = `${run}-AMOUNT`;
    const old = await request(referenceId, 600_000);
    const next = await request(referenceId, 700_000);
    expect(await approvals.getApproval(old.approvalId)).toMatchObject({ status: 'REJECTED', decisionNote: 'superseded' });

    await approvals.decideApproval(next.approvalId, 'checker', 'OPS_MGR', 'APPROVE');
    await expect(approvals.findUsableApproval('RETURN_REFUND', referenceId, 700_000)).resolves.toMatchObject({ approvalId: next.approvalId });
    await approvals.markExecuted(next.approvalId);
    await expect(approvals.findUsableApproval('RETURN_REFUND', referenceId, 700_000)).resolves.toBeUndefined();
  });
});
