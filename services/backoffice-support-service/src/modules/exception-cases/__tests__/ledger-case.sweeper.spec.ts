import { ExceptionCasesService } from '../exception-cases.service';
import { LedgerCaseClient, LedgerDiscrepancy } from '../ledger-case.client';
import { LedgerCaseSweeper } from '../ledger-case.sweeper';

const DUE = '2099-01-02T03:00:00.000Z';

const discrepancy = (over: Partial<LedgerDiscrepancy> = {}): LedgerDiscrepancy => ({
  caseId: 'case_B1_1',
  batchId: 'B1',
  orderId: 'O-1',
  transactionRef: 'TXN-1',
  kind: 'AMOUNT_MISMATCH',
  status: 'OPEN',
  discrepancyVnd: 3400,
  resolvedBy: '',
  resolutionNotes: '',
  evidenceReference: '',
  ...over,
});

describe('ledger discrepancies in the case queue', () => {
  let ledger: LedgerCaseClient;
  let known: LedgerDiscrepancy[];
  let cases: ExceptionCasesService;
  let sweeper: LedgerCaseSweeper;
  let assign: jest.SpyInstance;

  beforeEach(() => {
    known = [discrepancy()];
    ledger = new LedgerCaseClient();
    jest.spyOn(ledger, 'listOpen').mockImplementation(async () => known.filter((c) => c.status !== 'RESOLVED'));
    jest.spyOn(ledger, 'find').mockImplementation(async (id) => known.find((c) => c.caseId === id)!);
    assign = jest.spyOn(ledger, 'assign').mockResolvedValue(undefined);
    cases = new ExceptionCasesService(undefined, ledger);
    sweeper = new LedgerCaseSweeper(ledger, cases);
  });

  const mirrored = async () => (await cases.listCases()).filter((c) => c.caseId.startsWith('CASE-LEDGER-'));
  const resolveInLedger = () => {
    known = [discrepancy({ status: 'RESOLVED', resolvedBy: 'ops-01', resolutionNotes: 'surcharge' })];
  };

  it('opens one settlement case per open discrepancy', async () => {
    await sweeper.sweep();
    await sweeper.sweep();

    expect((await mirrored()).map((c) => [c.caseId, c.referenceId, c.category, c.status])).toEqual([
      ['CASE-LEDGER-case_B1_1', 'O-1', 'SETTLEMENT_MISMATCH', 'OPEN_UNASSIGNED'],
    ]);
  });

  it('refers to the transaction when the statement line has no order', async () => {
    known = [discrepancy({ orderId: '' })];
    await sweeper.sweep();

    expect((await mirrored())[0].referenceId).toBe('TXN-1');
  });

  it('closes the case once the ledger resolved it, even without an owner', async () => {
    await sweeper.sweep();
    resolveInLedger();
    await sweeper.sweep();

    const [item] = await mirrored();
    expect(item.status).toBe('RESOLVED_WITH_EVIDENCE');
    expect(item.resolutionEvidence).toContain('surcharge');
  });

  it('refuses to close by hand while the ledger still has it open', async () => {
    await sweeper.sweep();
    await cases.assignCase('CASE-LEDGER-case_B1_1', 'fin-02', 'mgr');

    await expect(cases.resolveCase('CASE-LEDGER-case_B1_1', 'mgr', '', 'done')).rejects.toMatchObject({
      response: { code: 'LEDGER_CASE_OPEN' },
    });
  });

  it('passes the owner and due time to the ledger', async () => {
    await sweeper.sweep();

    await cases.assignCase('CASE-LEDGER-case_B1_1', 'fin-02', 'mgr', { nextActionDueAt: DUE });
    expect(assign).toHaveBeenLastCalledWith('case_B1_1', 'fin-02', DUE);

    await cases.appendTimeline('CASE-LEDGER-case_B1_1', {
      actor: 'fin-02',
      action: 'Waiting for the bank',
      nextActionDueAt: '2099-02-01T00:00:00.000Z',
    });
    expect(assign).toHaveBeenLastCalledWith('case_B1_1', 'fin-02', '2099-02-01T00:00:00.000Z');
  });

  it('keeps the case unchanged when the ledger cannot take the assignment', async () => {
    await sweeper.sweep();
    assign.mockRejectedValue(new Error('ledger down'));

    await expect(cases.assignCase('CASE-LEDGER-case_B1_1', 'fin-02', 'mgr')).rejects.toThrow('ledger down');
    expect((await mirrored())[0]).toMatchObject({ ownerId: null, status: 'OPEN_UNASSIGNED' });
  });

  it('reports a failed tick and works again on the next one', async () => {
    const logged = jest.spyOn(console, 'error').mockImplementation(() => undefined);
    jest.spyOn(ledger, 'listOpen').mockRejectedValueOnce(new Error('ledger down'));

    await sweeper.sweep();
    await sweeper.sweep();

    expect(logged).toHaveBeenCalledTimes(1);
    expect(await mirrored()).toHaveLength(1);
    logged.mockRestore();
  });
});
