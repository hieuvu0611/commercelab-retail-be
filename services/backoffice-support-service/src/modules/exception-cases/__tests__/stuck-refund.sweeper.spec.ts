import { DatabaseService } from '../../../database/database.service';
import { ExceptionCasesService } from '../exception-cases.service';
import { StuckRefundSweeper } from '../stuck-refund.sweeper';

describe('stuck refund sweeper', () => {
  const queries: unknown[][] = [];
  let rows: { rma_id: string }[] = [];
  let failing = false;
  const database = new DatabaseService();
  jest.spyOn(database, 'query').mockImplementation(async (text, params) => {
    if (failing) throw new Error('database is down');
    queries.push([text, params]);
    return { rows, rowCount: rows.length, command: 'SELECT', oid: 0, fields: [] };
  });
  let cases: ExceptionCasesService;

  beforeEach(() => {
    queries.length = 0;
    rows = [{ rma_id: 'RMA-1' }];
    failing = false;
    cases = new ExceptionCasesService();
    delete process.env.REFUND_STUCK_AFTER_HOURS;
  });

  it('opens one REFUND_STUCK case per unpaid return older than the limit', async () => {
    const sweeper = new StuckRefundSweeper(database, cases);
    await sweeper.sweep();
    await sweeper.sweep();

    const opened = await cases.listCases({ category: 'REFUND_STUCK' });
    expect(opened.map((c) => [c.caseId, c.referenceId])).toEqual([['CASE-REFUND-RMA-1', 'RMA-1']]);
    expect((queries[0][0] as string)).toContain("status IN ('QC_PASSED', 'REFUND_PENDING')");
    expect(queries[0][1]).toEqual([24]);
  });

  it('reads the age limit from the environment', async () => {
    process.env.REFUND_STUCK_AFTER_HOURS = '48';
    await new StuckRefundSweeper(database, cases).sweep();

    expect(queries[0][1]).toEqual([48]);
  });

  it('reports a failed tick and works again on the next one', async () => {
    const logged = jest.spyOn(console, 'error').mockImplementation(() => undefined);
    const sweeper = new StuckRefundSweeper(database, cases);
    failing = true;
    await sweeper.sweep();
    failing = false;
    await sweeper.sweep();

    expect(logged).toHaveBeenCalledTimes(1);
    expect(await cases.listCases({ category: 'REFUND_STUCK' })).toHaveLength(1);
    logged.mockRestore();
  });
});
