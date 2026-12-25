import { ConflictException, ServiceUnavailableException } from '@nestjs/common';
import { AppController } from '../../../app.controller';
import { CaseCategory, ExceptionCasesService } from '../exception-cases.service';
import { FulfillmentCaseClient } from '../fulfillment-case.client';

class RecordingFulfillment extends FulfillmentCaseClient {
  readonly closed: string[] = [];
  down = false;

  async close(caseId: string): Promise<void> {
    if (this.down) throw new ServiceUnavailableException('fulfillment is down');
    this.closed.push(caseId);
  }
}

const intake = { referenceId: 'O-1', category: 'PAYMENT_AMOUNT_MISMATCH' as const, summary: 'mismatch' };

describe('case queue', () => {
  let service: ExceptionCasesService;
  let fulfillment: RecordingFulfillment;
  let controller: AppController;

  beforeEach(() => {
    service = new ExceptionCasesService();
    fulfillment = new RecordingFulfillment();
    controller = new AppController(
      null as never,
      null as never,
      service,
      null as never,
      null as never,
      null as never,
      null as never,
      fulfillment,
      null as never,
    );
  });

  it('keeps one case and one opening entry when the same caseId arrives twice', async () => {
    await service.createCase({ ...intake, caseId: 'CASE-O-1' });
    const again = await service.createCase({ ...intake, caseId: 'CASE-O-1', summary: 'repeat' });

    expect(again.summary).toBe('mismatch');
    expect(again.timeline).toHaveLength(1);
    expect((await service.listCases()).filter((c) => c.referenceId === 'O-1')).toHaveLength(1);
  });

  it('ignores a caseId chosen by a signed-in person and keeps one from an internal service', async () => {
    const staff = await controller.createExceptionCase(
      { user: { userId: 'staff', isInternal: false } },
      { ...intake, unknowns: 'Cause', caseId: 'CASE-CHOSEN' },
    );
    const internal = await controller.createExceptionCase(
      { user: { userId: 'system:internal', isInternal: true } },
      { ...intake, caseId: 'CASE-INTERNAL' },
    );

    expect(staff.data.caseId).not.toBe('CASE-CHOSEN');
    expect(internal.data.caseId).toBe('CASE-INTERNAL');
  });

  it('refuses to resolve a case that has no owner', async () => {
    await service.createCase({ ...intake, caseId: 'CASE-O-1' });

    await expect(service.resolveCase('CASE-O-1', 'lead', 'proof')).rejects.toThrow(ConflictException);
    await expect(service.resolveCase('CASE-O-1', 'lead', 'proof')).rejects.toMatchObject({
      response: { code: 'CASE_HAS_NO_OWNER' },
    });
    expect((await service.getCase('CASE-O-1')).status).toBe('OPEN_UNASSIGNED');
  });

  it('leaves a resolved case unchanged when it is resolved again', async () => {
    await service.createCase({ ...intake, caseId: 'CASE-O-1' });
    await service.assignCase('CASE-O-1', 'owner', 'lead');
    await service.resolveCase('CASE-O-1', 'lead', 'first proof');
    const again = await service.resolveCase('CASE-O-1', 'other', 'second proof');

    expect(again.resolutionEvidence).toBe('first proof');
    expect(again.timeline).toHaveLength(3);
  });

  it('marks an unresolved case past its next action deadline as overdue and keeps it open', async () => {
    const created = await service.createCase({ ...intake, caseId: 'CASE-O-1' });
    expect(created.isActionOverdue).toBe(false);
    jest.useFakeTimers().setSystemTime(Date.now() + 3 * 60 * 60 * 1000);
    try {
      const late = await service.getCase('CASE-O-1');
      expect(late.isActionOverdue).toBe(true);
      expect(late.status).toBe('OPEN_UNASSIGNED');
      expect((await service.listCases()).find((c) => c.caseId === 'CASE-O-1')?.isActionOverdue).toBe(true);
    } finally {
      jest.useRealTimers();
    }
  });

  async function ownedCase(category: CaseCategory) {
    await service.createCase({ ...intake, category, caseId: 'CASE-SHP-1' });
    await service.assignCase('CASE-SHP-1', 'owner', 'lead');
  }

  const resolve = () =>
    controller.resolveExceptionCase({ user: { userId: 'lead' } }, 'CASE-SHP-1', 'proof');

  it.each<CaseCategory>(['PICK_SHORTFALL', 'DELIVERY_FAILED', 'PARTIAL_DELIVERY'])(
    'closes the warehouse case before resolving a %s case',
    async (category) => {
      await ownedCase(category);
      await resolve();

      expect(fulfillment.closed).toEqual(['CASE-SHP-1']);
      expect((await service.getCase('CASE-SHP-1')).status).toBe('RESOLVED_WITH_EVIDENCE');
    },
  );

  it('keeps the case open when fulfillment cannot close it', async () => {
    await ownedCase('PICK_SHORTFALL');
    fulfillment.down = true;

    await expect(resolve()).rejects.toThrow(ServiceUnavailableException);
    expect((await service.getCase('CASE-SHP-1')).status).toBe('ASSIGNED_IN_PROGRESS');
  });

  it('does not touch the warehouse case when the resolve is refused', async () => {
    await service.createCase({ ...intake, category: 'PICK_SHORTFALL', caseId: 'CASE-SHP-1' });

    await expect(resolve()).rejects.toThrow(ConflictException);
    expect(fulfillment.closed).toEqual([]);
  });

  it('does not call fulfillment for other categories', async () => {
    await ownedCase('TRANSFER_DISCREPANCY');
    await resolve();

    expect(fulfillment.closed).toEqual([]);
  });
});
