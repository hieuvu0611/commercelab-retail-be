import { FulfillmentCaseClient } from '../modules/exception-cases/fulfillment-case.client';
import { BadRequestException, ForbiddenException, ValidationPipe } from '@nestjs/common';
import { AppController } from '../app.controller';
import { MakerCheckerPolicyService } from '../common/guards/maker-checker.guard';
import { PaymentClient } from '../modules/returns-rma/payment.client';
import { ReturnsRmaService } from '../modules/returns-rma/returns.service';
import { CreateOrderReturnRequestDto, CreateReturnRequestDto } from '../modules/returns-rma/create-return.dto';
import { seedSc01Order } from '../modules/returns-rma/__tests__/sc01-order.fixture';

describe('AppController security & policy enforcement (BE-T2, BE-T3, BE-T4)', () => {
  let controller: AppController;
  let returnsService: ReturnsRmaService;
  let makerChecker: MakerCheckerPolicyService;

  beforeEach(() => {
    const paymentClient = new PaymentClient();
    makerChecker = new MakerCheckerPolicyService();
    returnsService = new ReturnsRmaService(undefined as any, paymentClient, makerChecker);
    seedSc01Order(returnsService, paymentClient);
    controller = new AppController(
      makerChecker,
      returnsService,
      undefined as any,
      undefined as any,
      undefined as any,
      undefined as any,
      undefined as any,
      new FulfillmentCaseClient(),
      undefined as never,
    );
  });

  it('accepts an order ID in the route and requires it on the general returns endpoint', async () => {
    const pipe = new ValidationPipe({ transform: true, whitelist: true, forbidNonWhitelisted: true });
    const payload = {
      reason: 'DEFECTIVE',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
    };
    const body = await pipe.transform(payload, { type: 'body', metatype: CreateOrderReturnRequestDto });
    const result = await controller.createOrderReturn({ user: { userId: 'user-lan' } }, 'O-001', body);
    expect(result.data.orderId).toBe('O-001');
    await expect(pipe.transform(payload, { type: 'body', metatype: CreateReturnRequestDto }))
      .rejects.toThrow(BadRequestException);
  });

  it('returns the same return for the same Idempotency-Key of the same customer only', async () => {
    returnsService.seedCeiling({
      orderId: 'O-KEY',
      skuId: 'SKU-KEY',
      warehouseId: 'WH-HCM-01',
      deliveredQty: 3,
      allocatedUnitPaidVnd: 100_000,
      shippingFeeVnd: 0,
      deliveredAt: new Date().toISOString(),
    });
    const body = { orderId: 'O-KEY', reason: 'CHANGED_MIND', lines: [{ skuId: 'SKU-KEY', quantity: 1 }] };
    const lan = { user: { userId: 'user-lan', roles: ['CUSTOMER'] } };

    const first = await controller.createReturn(lan, { ...body, rmaId: 'RET-CHOSEN-BY-CALLER' }, 'key-1');
    const retried = await controller.createReturn(lan, body, 'key-1');
    const viaOrderRoute = await controller.createOrderReturn(lan, 'O-KEY', body, 'key-1');
    const other = await controller.createReturn({ user: { userId: 'user-mai', roles: ['CUSTOMER'] } }, body, 'key-1');
    const internal = await controller.createReturn(
      { user: { userId: 'system:internal', isInternal: true } },
      { ...body, rmaId: 'RET-INTERNAL' },
      'key-1',
    );

    expect(first.data.returnId).toMatch(/^RET-[0-9a-f]{24}$/);
    expect(retried.data.returnId).toBe(first.data.returnId);
    expect(viaOrderRoute.data.returnId).toBe(first.data.returnId);
    expect(other.data.returnId).not.toBe(first.data.returnId);
    expect(internal.data.returnId).toBe('RET-INTERNAL');
    expect(returnsService.listReturns({ orderId: 'O-KEY' })).toHaveLength(3);
  });

  it('blocks cross-customer IDOR on GET /api/v1/returns/:returnId and GET /api/v1/orders/:orderId/returns', async () => {
    const rma = await returnsService.openRmaRequest(
      {
        orderId: 'O-001',
        reason: 'CHANGED_MIND',
        lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
      },
      'user-lan',
    );

    await expect(
      controller.getReturnDetail({ user: { userId: 'user-other', roles: ['CUSTOMER'], warehouses: [] } }, rma.returnId),
    ).rejects.toThrow(ForbiddenException);

    await expect(
      controller.listOrderReturns({ user: { userId: 'user-other', roles: ['CUSTOMER'], warehouses: [] } }, 'O-001'),
    ).rejects.toThrow(ForbiddenException);

    const own = await controller.getReturnDetail(
      { user: { userId: 'user-lan', roles: ['CUSTOMER'], warehouses: [] } },
      rma.returnId,
    );
    expect(own.data.returnId).toBe(rma.returnId);
  });

  it('filters backoffice returns by warehouse scope and blocks out-of-scope warehouse receive', async () => {
    returnsService.seedCeiling({
      orderId: 'O-HN',
      skuId: 'SKU-HN-1',
      warehouseId: 'WH-HN-01',
      deliveredQty: 1,
      allocatedUnitPaidVnd: 100_000,
      shippingFeeVnd: 0,
      deliveredAt: new Date().toISOString(),
    });
    const hnRma = await returnsService.openRmaRequest(
      { orderId: 'O-HN', reason: 'DEFECTIVE', lines: [{ skuId: 'SKU-HN-1', quantity: 1 }] },
      'user-hn',
    );

    const hcmUser = { userId: 'staff-hcm', roles: ['WAREHOUSE_STAFF'], warehouses: ['WH-HCM-01'] };
    const listRes = await controller.listBackofficeReturns({ user: hcmUser });
    expect(listRes.data.some((r) => r.returnId === hnRma.returnId)).toBe(false);

    await expect(controller.receiveReturnParcel({ user: hcmUser }, hnRma.returnId)).rejects.toThrow(
      ForbiddenException,
    );
  });

  it('gives the approval feed to internal services only, without superseded requests', async () => {
    const request = (amountVnd: number) => makerChecker.createApprovalRequest({
      requestType: 'RETURN_REFUND', referenceId: 'RET-FEED', amountVnd, makerUserId: 'agent-1', reason: 'r',
    });
    await request(600_000);
    const current = await request(700_000);

    await expect(
      controller.approvalFeed({ user: { userId: 'boss', roles: ['ADMIN'], warehouses: [] } }),
    ).rejects.toThrow(ForbiddenException);
    const feed = await controller.approvalFeed({ user: { userId: 'system:internal', roles: ['ADMIN'], warehouses: ['*'], isInternal: true } });
    expect(feed.data).toEqual([{
      approvalId: current.approvalId, requestType: 'RETURN_REFUND', amountVnd: 700_000, status: 'PENDING',
      makerUserId: 'agent-1', createdAt: current.createdAt, changedAt: current.updatedAt,
    }]);
  });

  it('evaluates full roles array in decideApproval', async () => {
    const app = await makerChecker.createApprovalRequest({
      requestType: 'EXCEPTION_REFUND',
      referenceId: 'RET-HIGH',
      amountVnd: 900_000,
      makerUserId: 'agent-1',
      reason: 'High value exception',
    });

    const decided = await controller.decideApproval(
      { user: { userId: 'mgr-1', roles: ['SUPPORT_AGENT', 'FINANCE_MGR'], warehouses: ['ALL'] } },
      app.approvalId,
      'APPROVE',
      'Verified receipts',
    );
    expect(decided.data.status).toBe('APPROVED');
    expect(decided.data.checkerRole).toBe('FINANCE_MGR');
  });
});
