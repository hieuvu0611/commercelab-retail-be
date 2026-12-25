import { DatabaseService } from '../../../database/database.service';
import { ExceptionCasesService } from '../exception-cases.service';

const DUE = '2099-01-02T03:00:00.000Z';

describe('case follow-up, unknowns and closure conditions (section 17)', () => {
  let cases: ExceptionCasesService;

  beforeEach(() => {
    cases = new ExceptionCasesService();
  });

  const open = () =>
    cases.createCase({ referenceId: 'O-9', category: 'DELIVERY_FAILED', summary: 'Parcel not delivered' });

  it('gives a system-opened case closure conditions for its category and empty unknowns', async () => {
    const item = await open();

    expect(item.closureConditions).not.toBe('');
    expect(item.unknowns).toBe('');
    expect(item.nextAction).toBe('');
  });

  it('keeps what staff record when opening a case by hand', async () => {
    const item = await cases.createCase({
      referenceId: 'O-9',
      category: 'DELIVERY_FAILED',
      summary: 'Parcel not delivered',
      unknowns: 'Where the parcel is',
      closureConditions: 'Carrier confirms delivery',
      nextAction: 'Call the carrier',
      nextActionDueAt: DUE,
    });

    expect(item).toMatchObject({
      unknowns: 'Where the parcel is',
      closureConditions: 'Carrier confirms delivery',
      nextAction: 'Call the carrier',
      nextActionDeadline: DUE,
    });
  });

  it('sets the next action and its due time on assignment', async () => {
    const { caseId } = await open();

    const item = await cases.assignCase(caseId, 'an', 'lead', { nextAction: 'Call the carrier', nextActionDueAt: DUE });

    expect(item).toMatchObject({ ownerId: 'an', nextAction: 'Call the carrier', nextActionDeadline: DUE });
    expect(item.timeline.at(-1)).toMatchObject({ nextAction: 'Call the carrier', nextActionDueAt: DUE });
  });

  it('moves the deadline and edits unknowns from a timeline update', async () => {
    const { caseId } = await open();

    await cases.appendTimeline(caseId, {
      actor: 'an',
      action: 'Carrier called',
      nextActionDueAt: DUE,
      unknowns: 'Driver not reachable',
    });

    const item = await cases.getCase(caseId);
    expect(item).toMatchObject({ nextActionDeadline: DUE, unknowns: 'Driver not reachable', isActionOverdue: false });
  });

  it('keeps the follow-up when an update does not mention it', async () => {
    const { caseId } = await open();
    await cases.assignCase(caseId, 'an', 'lead', { nextAction: 'Call', nextActionDueAt: DUE });

    const item = await cases.appendTimeline(caseId, { actor: 'an', action: 'Noted' });

    expect(item).toMatchObject({ nextAction: 'Call', nextActionDeadline: DUE });
  });

  it.each(['soon', '2000-01-01T00:00:00.000Z'])('refuses the due time %s and changes nothing', async (nextActionDueAt) => {
    const { caseId } = await open();

    await expect(cases.assignCase(caseId, 'an', 'lead', { nextActionDueAt })).rejects.toThrow('nextActionDueAt');
    expect((await cases.getCase(caseId)).ownerId).toBeNull();
  });

  it('refuses a category that does not exist', async () => {
    await expect(
      cases.createCase({ referenceId: 'O-9', category: 'NOPE' as never, summary: 'x' }),
    ).rejects.toThrow('category');
  });

  it('never rewrites the owner or status from a timeline update', async () => {
    const statements: string[] = [];
    const database = new DatabaseService();
    jest.spyOn(database, 'query').mockImplementation(async (text) => {
      statements.push(text);
      const row = {
        case_id: 'CASE-1',
        status: 'OPEN_UNASSIGNED',
        sla_first_assign_due_at: DUE,
        next_action_deadline: DUE,
        created_at: DUE,
        updated_at: DUE,
        timeline_json: [],
      };
      return { rows: [row], rowCount: 1, command: 'SELECT', oid: 0, fields: [] };
    });

    await new ExceptionCasesService(database).appendTimeline('CASE-1', { actor: 'an', action: 'Noted' });

    const update = statements.find((text) => text.startsWith('UPDATE'))!;
    expect(update).not.toMatch(/owner_id|status/);
    expect(update).toContain('timeline_json || $1::jsonb');
  });
});
