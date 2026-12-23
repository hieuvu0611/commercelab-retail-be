import { BadRequestException, ConflictException, ForbiddenException, NotFoundException } from '@nestjs/common';
import { MakerCheckerPolicyService } from '../maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';

describe('MakerCheckerPolicyService', () => {
  let service: MakerCheckerPolicyService;

  beforeEach(() => {
    service = new MakerCheckerPolicyService();
  });

  it('propagates approval insert failures and reads only persisted records when a database is configured', async () => {
    const db = new DatabaseService();
    const query = jest.spyOn(db, 'query')
      .mockResolvedValueOnce({ rows: [], command: 'UPDATE', rowCount: 0, oid: 0, fields: [] })
      .mockRejectedValueOnce(new Error('write failed'))
      .mockResolvedValue({ rows: [], command: 'SELECT', rowCount: 0, oid: 0, fields: [] });
    jest.spyOn(db, 'transaction').mockImplementation((work) => work({ query: db.query.bind(db) } as never));
    const environment = jest.replaceProperty(process, 'env', {
      ...process.env, DATABASE_URL_SUPPORT: 'postgres://test',
    });
    try {
      const durable = new MakerCheckerPolicyService(db);
      await expect(durable.createApprovalRequest({
        requestType: 'EXCEPTION_REFUND', referenceId: 'RMA-DB', amountVnd: 10,
        makerUserId: 'maker', reason: 'Refund',
      })).rejects.toThrow('write failed');
      expect(query).toHaveBeenCalledTimes(2);
      await expect(durable.findUsableApproval('EXCEPTION_REFUND', 'RMA-DB', 10)).resolves.toBeUndefined();
    } finally {
      environment.restore();
      query.mockRestore();
    }
  });

  describe('Validation & Policy P10 (Maker != Checker)', () => {
    it('rejects when maker or checker is missing', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'EXCEPTION_REFUND',
          makerUserId: '',
          checkerUserId: 'user-2',
          checkerRole: 'CSKH_LEAD',
          amountVnd: 100000,
          quantityDiff: 0,
        }),
      ).toThrow(BadRequestException);
    });

    it('strictly rejects when maker equals checker (P10 invariant)', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'EXCEPTION_REFUND',
          makerUserId: 'user-1',
          checkerUserId: 'user-1',
          checkerRole: 'CSKH_LEAD',
          amountVnd: 100000,
          quantityDiff: 0,
        }),
      ).toThrow(ForbiddenException);
    });
  });

  describe('EXCEPTION_REFUND thresholds (00:22)', () => {
    it('allows exception refund <= 500,000 for CSKH_LEAD', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'EXCEPTION_REFUND',
          makerUserId: 'user-maker',
          checkerUserId: 'user-checker',
          checkerRole: 'CSKH_LEAD',
          amountVnd: 500000,
          quantityDiff: 0,
        }),
      ).not.toThrow();
    });

    it('rejects exception refund > 500,000 when approved by CSKH_LEAD', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'EXCEPTION_REFUND',
          makerUserId: 'user-maker',
          checkerUserId: 'user-checker',
          checkerRole: 'CSKH_LEAD',
          amountVnd: 500001,
          quantityDiff: 0,
        }),
      ).toThrow(ForbiddenException);
    });

    it('allows exception refund > 500,000 when approved by OPS_MGR or FINANCE_MGR', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'EXCEPTION_REFUND',
          makerUserId: 'user-maker',
          checkerUserId: 'user-checker',
          checkerRole: 'OPS_MGR',
          amountVnd: 1000000,
          quantityDiff: 0,
        }),
      ).not.toThrow();
    });
  });

  describe('STOCK_ADJUSTMENT thresholds (00:22)', () => {
    it('allows stock adjustment <= 5 units and <= 2,000,000 VND for WAREHOUSE_MGR', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'STOCK_ADJUSTMENT',
          makerUserId: 'wh-staff',
          checkerUserId: 'wh-manager',
          checkerRole: 'WAREHOUSE_MGR',
          amountVnd: 1500000,
          quantityDiff: -3,
        }),
      ).not.toThrow();
    });

    it('rejects stock adjustment > 5 units when approved by WAREHOUSE_MGR', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'STOCK_ADJUSTMENT',
          makerUserId: 'wh-staff',
          checkerUserId: 'wh-manager',
          checkerRole: 'WAREHOUSE_MGR',
          amountVnd: 1500000,
          quantityDiff: -6,
        }),
      ).toThrow(ForbiddenException);
    });

    it('rejects stock adjustment > 2,000,000 VND when approved by WAREHOUSE_MGR', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'STOCK_ADJUSTMENT',
          makerUserId: 'wh-staff',
          checkerUserId: 'wh-manager',
          checkerRole: 'WAREHOUSE_MGR',
          amountVnd: 2500000,
          quantityDiff: -2,
        }),
      ).toThrow(ForbiddenException);
    });

    it('allows large stock adjustment (> 5 units or > 2,000,000 VND) for SUPPLY_CHAIN_MGR or ADMIN', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'STOCK_ADJUSTMENT',
          makerUserId: 'wh-staff',
          checkerUserId: 'sc-manager',
          checkerRole: 'SUPPLY_CHAIN_MGR',
          amountVnd: 5000000,
          quantityDiff: -10,
        }),
      ).not.toThrow();
    });
  });

  describe('PURCHASE_ORDER thresholds (00:22)', () => {
    it('allows PO <= 20,000,000 VND for PROCUREMENT_MGR', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'PURCHASE_ORDER',
          makerUserId: 'proc-buyer',
          checkerUserId: 'proc-mgr',
          checkerRole: 'PROCUREMENT_MGR',
          amountVnd: 18000000,
          quantityDiff: 50,
        }),
      ).not.toThrow();
    });

    it('rejects PO > 20,000,000 VND when approved by PROCUREMENT_MGR', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'PURCHASE_ORDER',
          makerUserId: 'proc-buyer',
          checkerUserId: 'proc-mgr',
          checkerRole: 'PROCUREMENT_MGR',
          amountVnd: 25000000,
          quantityDiff: 100,
        }),
      ).toThrow(ForbiddenException);
    });

    it('allows PO > 20,000,000 VND when approved by OPS_DIRECTOR or FINANCE_MGR', () => {
      expect(() =>
        service.validateApproval({
          requestType: 'PURCHASE_ORDER',
          makerUserId: 'proc-buyer',
          checkerUserId: 'ops-director',
          checkerRole: 'OPS_DIRECTOR',
          amountVnd: 50000000,
          quantityDiff: 200,
        }),
      ).not.toThrow();
    });
  });

  describe('one approval for one type, reference and amount', () => {
    const request = (amountVnd: number, requestType: 'RETURN_REFUND' | 'EXCEPTION_REFUND' = 'RETURN_REFUND') =>
      service.createApprovalRequest({ requestType, referenceId: 'RMA-BIND', amountVnd, makerUserId: 'maker', reason: 'r' });
    const approve = (approvalId: string) => service.decideApproval(approvalId, 'checker', 'OPS_MGR', 'APPROVE');

    it.each(['RETURN_REFUND', 'EXCEPTION_REFUND'] as const)('refuses a warehouse manager for %s above 500,000', async (type) => {
      const created = await request(500_001, type);
      await expect(
        service.decideApproval(created.approvalId, 'wh', 'WAREHOUSE_MGR', 'APPROVE'),
      ).rejects.toThrow(ForbiddenException);
    });

    it('refuses a second open request for the same amount, waiting or approved', async () => {
      const first = await request(600_000);
      await expect(request(600_000)).rejects.toThrow('An approval request is already open');
      await approve(first.approvalId);
      await expect(request(600_000)).rejects.toThrow('An approval request is already open');
    });

    it('replaces an open request for an old amount', async () => {
      const old = await request(600_000);
      await approve(old.approvalId);
      const next = await request(700_000);

      expect((await service.getApproval(old.approvalId))).toMatchObject({ status: 'REJECTED', decisionNote: 'superseded' });
      expect(next.status).toBe('PENDING');
    });

    it('offers an approved record only until it is executed', async () => {
      const created = await request(600_000);
      await expect(service.findUsableApproval('RETURN_REFUND', 'RMA-BIND', 600_000)).resolves.toBeUndefined();
      await approve(created.approvalId);
      await expect(service.findUsableApproval('EXCEPTION_REFUND', 'RMA-BIND', 600_000)).resolves.toBeUndefined();
      await expect(service.findUsableApproval('RETURN_REFUND', 'RMA-BIND', 600_001)).resolves.toBeUndefined();
      await expect(service.findUsableApproval('RETURN_REFUND', 'RMA-BIND', 600_000)).resolves.toMatchObject({ approvalId: created.approvalId });

      await service.markExecuted(created.approvalId);

      await expect(service.findUsableApproval('RETURN_REFUND', 'RMA-BIND', 600_000)).resolves.toBeUndefined();
      expect((await service.getApproval(created.approvalId))?.status).toBe('EXECUTED');
    });
  });

  describe('Lifecycle: create, get, list, decide', () => {
    it('creates and lists approvals correctly', async () => {
      const created = await service.createApprovalRequest({
        requestType: 'STOCK_ADJUSTMENT',
        referenceId: 'ST-001',
        amountVnd: 600000,
        quantityDiff: -2,
        makerUserId: 'staff-minh',
        reason: 'Shortage detected during stocktake',
      });

      expect(created.approvalId).toBeDefined();
      expect(created.status).toBe('PENDING');

      const item = await service.getApproval(created.approvalId);
      expect(item).toBeDefined();
      expect(item?.referenceId).toBe('ST-001');

      const list = await service.listApprovals({ status: 'PENDING', requestType: 'STOCK_ADJUSTMENT' });
      expect(list.length).toBe(1);
    });

    it('rejects self-approval on decideApproval', async () => {
      const created = await service.createApprovalRequest({
        requestType: 'EXCEPTION_REFUND',
        referenceId: 'RMA-001',
        amountVnd: 300000,
        makerUserId: 'staff-an',
        reason: 'Customer goodwill refund',
      });

      await expect(
        service.decideApproval(created.approvalId, 'staff-an', 'SUPPORT_LEAD', 'APPROVE'),
      ).rejects.toThrow(ForbiddenException);
    });

    it('successfully approves with second checker and prevents duplicate decide', async () => {
      const created = await service.createApprovalRequest({
        requestType: 'EXCEPTION_REFUND',
        referenceId: 'RMA-002',
        amountVnd: 300000,
        makerUserId: 'staff-an',
        reason: 'Customer goodwill refund',
      });

      const approved = await service.decideApproval(
        created.approvalId,
        'lead-binh',
        'SUPPORT_LEAD',
        'APPROVE',
        'Approved after reviewing photos',
      );

      expect(approved.status).toBe('APPROVED');
      expect(approved.checkerUserId).toBe('lead-binh');
      expect(approved.decisionNote).toBe('Approved after reviewing photos');

      // Attempting to decide again must throw ConflictException
      await expect(
        service.decideApproval(created.approvalId, 'lead-binh', 'SUPPORT_LEAD', 'REJECT'),
      ).rejects.toThrow(ConflictException);
    });

    it('throws NotFoundException on unknown approvalId', async () => {
      await expect(
        service.decideApproval('APP-UNKNOWN', 'checker', 'ADMIN', 'APPROVE'),
      ).rejects.toThrow(NotFoundException);
    });

    it('evaluates full checkerRole array when multiple roles exist on token', async () => {
      const created = await service.createApprovalRequest({
        requestType: 'EXCEPTION_REFUND',
        referenceId: 'RMA-HIGH-01',
        amountVnd: 900_000,
        makerUserId: 'staff-an',
        reason: 'High value exception refund',
      });

      const approved = await service.decideApproval(
        created.approvalId,
        'fin-mgr',
        ['SUPPORT_AGENT', 'FINANCE_MGR'],
        'APPROVE',
      );
      expect(approved.status).toBe('APPROVED');
      expect(approved.checkerRole).toBe('FINANCE_MGR');
    });
  });
});
