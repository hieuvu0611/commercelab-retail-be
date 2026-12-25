import { DatabaseService } from '../../../database/database.service';
import { ExceptionCasesService } from '../exception-cases.service';
import { StuckRefundSweeper } from '../stuck-refund.sweeper';

const onPostgres = process.env.DATABASE_URL_SUPPORT ? describe : describe.skip;

onPostgres('case queue against Postgres', () => {
  const run = `IT-${Date.now()}`;
  let database: DatabaseService;
  let cases: ExceptionCasesService;

  beforeAll(() => {
    database = new DatabaseService();
    database.onModuleInit();
    cases = new ExceptionCasesService(database);
  });

  afterAll(async () => {
    await database.query('DELETE FROM support.exception_cases WHERE reference_id LIKE $1', [`${run}%`]);
    await database.query('DELETE FROM support.rma_requests WHERE rma_id LIKE $1', [`${run}%`]);
    await database.onModuleDestroy();
  });

  it('keeps one case when the same long id arrives twice at once', async () => {
    const caseId = `CASE-${run}-${'x'.repeat(100)}`;
    const intake = { caseId, referenceId: run, category: 'PICK_SHORTFALL' as const, summary: 'short' };
    const [first, second] = await Promise.all([cases.createCase(intake), cases.createCase(intake)]);

    expect([first.caseId, second.caseId]).toEqual([caseId, caseId]);
    const rows = await database.query('SELECT timeline_json FROM support.exception_cases WHERE case_id = $1', [caseId]);
    expect(rows.rows).toHaveLength(1);
    expect(rows.rows[0].timeline_json).toHaveLength(1);
  });

  it('opens one case for a return that stayed unpaid past the limit', async () => {
    const rmaId = `${run}-OLD`;
    for (const [id, age] of [[rmaId, 25], [`${run}-NEW`, 1]] as const) {
      await database.query(
        `INSERT INTO support.rma_requests (rma_id, order_id, customer_id, warehouse_id, status, reason, updated_at)
         VALUES ($1, $1, 'user-lan', 'WH-HCM-01', 'QC_PASSED', 'DEFECTIVE', NOW() - make_interval(hours => $2))`,
        [id, age],
      );
    }
    const sweeper = new StuckRefundSweeper(database, cases);
    await sweeper.sweep();
    await sweeper.sweep();

    const opened = (await cases.listCases({ category: 'REFUND_STUCK' })).filter((c) => c.referenceId.startsWith(run));
    expect(opened.map((c) => c.caseId)).toEqual([`CASE-REFUND-${rmaId}`]);
  });

  it('keeps the follow-up, unknowns and closure conditions across updates', async () => {
    const { caseId } = await cases.createCase({
      referenceId: `${run}-FOLLOW`,
      category: 'DELIVERY_FAILED',
      summary: 'not delivered',
      unknowns: 'Where the parcel is',
    });
    const due = '2099-01-02T03:00:00.000Z';
    await cases.assignCase(caseId, 'an', 'lead', { nextAction: 'Call', nextActionDueAt: due });
    await cases.appendTimeline(caseId, { actor: 'an', action: 'Called', closureConditions: 'Carrier confirms' });

    expect(await cases.getCase(caseId)).toMatchObject({
      nextAction: 'Call',
      nextActionDeadline: due,
      unknowns: 'Where the parcel is',
      closureConditions: 'Carrier confirms',
    });
  });
});
