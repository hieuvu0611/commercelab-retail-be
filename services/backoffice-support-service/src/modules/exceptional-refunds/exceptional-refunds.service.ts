import { BadRequestException, ConflictException, ForbiddenException, Injectable, NotFoundException } from '@nestjs/common';
import { IsInt, IsNotEmpty, IsString, MaxLength, Min } from 'class-validator';
import { randomUUID } from 'crypto';
import { ApprovalRecord, MakerCheckerPolicyService } from '../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../database/database.service';
import { OrderClient } from '../returns-rma/order.client';
import { PaymentClient } from '../returns-rma/payment.client';

const MAX_REASON_LENGTH = 500;
const COUNTER_SALE_PREFIX = 'POS_';
const EXCHANGE_PAYMENT_METHOD = 'EXCHANGE';

export class ExceptionalRefundDto {
  @IsInt()
  @Min(1)
  amountVnd: number;

  @IsString()
  @IsNotEmpty()
  @MaxLength(MAX_REASON_LENGTH)
  reason: string;
}

export type ExceptionalRefundStatus = 'REQUESTED' | 'PAYING' | 'PAID';

export interface ExceptionalRefund {
  refundId: string;
  orderId: string;
  amountVnd: number;
  reason: string;
  requestedBy: string;
  status: ExceptionalRefundStatus;
  paidBy?: string;
  createdAt: string;
  paidAt?: string;
}

export interface ExceptionalRefundView extends ExceptionalRefund {
  approvalId: string;
  approvalStatus: ApprovalRecord['status'];
}

@Injectable()
export class ExceptionalRefundsService {
  private readonly refunds = new Map<string, ExceptionalRefund>();

  constructor(
    private readonly db: DatabaseService,
    private readonly paymentClient: PaymentClient,
    private readonly makerChecker: MakerCheckerPolicyService,
    private readonly orderClient: OrderClient,
  ) {}

  async request(orderId: string, amountVnd: number, reason: string, actor: string): Promise<ExceptionalRefundView> {
    const trimmedReason = reason?.trim();
    if (!Number.isSafeInteger(amountVnd) || amountVnd <= 0 || !trimmedReason) {
      throw new BadRequestException('A whole positive amount and a reason are required');
    }
    await this.assertRefundable(orderId, amountVnd);

    const refund: ExceptionalRefund = {
      refundId: `EXR-${randomUUID()}`,
      orderId,
      amountVnd,
      reason: trimmedReason,
      requestedBy: actor,
      status: 'REQUESTED',
      createdAt: new Date().toISOString(),
    };
    const approval = await this.open(refund);
    return this.view(refund, approval);
  }

  async list(orderId: string): Promise<ExceptionalRefundView[]> {
    const refunds = await this.load('order_id', orderId);
    const approvals = await this.makerChecker.listApprovals({ requestType: 'EXCEPTION_REFUND' });
    return refunds.map((refund) => this.view(refund, approvals.find((item) => item.referenceId === refund.refundId)));
  }

  async withOrderIds(approvals: ApprovalRecord[]): Promise<Array<ApprovalRecord & { orderId?: string }>> {
    const refundIds = approvals.filter((item) => item.requestType === 'EXCEPTION_REFUND').map((item) => item.referenceId);
    const orderIds = await this.orderIdsOf(refundIds);
    return approvals.map((item) => {
      const orderId = orderIds.get(item.referenceId);
      return orderId ? { ...item, orderId } : item;
    });
  }

  private async orderIdsOf(refundIds: string[]): Promise<Map<string, string>> {
    const db = this.database();
    if (!db) {
      return new Map(Array.from(this.refunds.values()).map((refund) => [refund.refundId, refund.orderId]));
    }
    if (refundIds.length === 0) return new Map();
    const result = await db.query(
      'SELECT refund_id, order_id FROM support.exceptional_refunds WHERE refund_id = ANY($1)',
      [refundIds],
    );
    return new Map(result.rows.map((row) => [row.refund_id, row.order_id]));
  }

  async pay(refundId: string, actor: string): Promise<ExceptionalRefundView> {
    const refund = await this.find(refundId);
    const approval = await this.makerChecker.findUsableApproval('EXCEPTION_REFUND', refundId, refund.amountVnd);
    if (refund.status === 'PAID') {
      if (approval) await this.makerChecker.markExecuted(approval.approvalId);
      throw new ConflictException('This refund has already been paid');
    }
    if (!approval) {
      throw new ForbiddenException('This refund has not been approved');
    }

    const claimedNow = await this.move(refundId, 'REQUESTED', 'PAYING');
    if (!claimedNow && (await this.find(refundId)).status !== 'PAYING') {
      throw new ConflictException('This refund changed before it could be paid');
    }
    try {
      await this.paymentClient.reserveRefundCeiling(refund.orderId, refund.amountVnd, refundId);
    } catch (error) {
      if (claimedNow && error instanceof ConflictException) {
        await this.move(refundId, 'PAYING', 'REQUESTED');
      }
      throw error;
    }
    await this.paymentClient.executeRefundPayout(refund.orderId, refund.amountVnd, refundId, 'EXCEPTION_REFUND');
    await this.move(refundId, 'PAYING', 'PAID', actor);
    await this.makerChecker.markExecuted(approval.approvalId);

    return this.view(await this.find(refundId), await this.makerChecker.getApproval(approval.approvalId));
  }

  private async assertRefundable(orderId: string, amountVnd: number): Promise<void> {
    const order = await this.orderClient.getOrder(orderId);
    if (!order) throw new NotFoundException(`Order ${orderId} was not found`);
    if (order.paymentMethod?.startsWith(COUNTER_SALE_PREFIX)) {
      throw new ConflictException('A counter sale has no payment record, so it cannot be refunded here');
    }
    if (order.paymentMethod === EXCHANGE_PAYMENT_METHOD) {
      throw new ConflictException('A replacement order has nothing to refund');
    }
    const summary = await this.paymentClient.readCurrentSummary(orderId);
    if (!summary || summary.capturedAmount <= 0) {
      throw new ConflictException('No money has been collected for this order');
    }
    if (amountVnd > summary.remainingRefundable) {
      throw new ConflictException(
        `Only ${summary.remainingRefundable.toLocaleString('en-US')} VND can still be refunded for this order`,
      );
    }
  }

  private view(refund: ExceptionalRefund, approval: ApprovalRecord | undefined): ExceptionalRefundView {
    if (!approval) throw new NotFoundException(`Approval of refund ${refund.refundId} was not found`);
    return { ...refund, approvalId: approval.approvalId, approvalStatus: approval.status };
  }

  private database(): DatabaseService | undefined {
    return process.env.DATABASE_URL_SUPPORT ? this.db : undefined;
  }

  private async open(refund: ExceptionalRefund): Promise<ApprovalRecord> {
    const approvalRequest = {
      requestType: 'EXCEPTION_REFUND' as const,
      referenceId: refund.refundId,
      amountVnd: refund.amountVnd,
      makerUserId: refund.requestedBy,
      reason: refund.reason,
    };
    const db = this.database();
    if (!db) {
      this.refunds.set(refund.refundId, refund);
      return this.makerChecker.createApprovalRequest(approvalRequest);
    }
    return db.transaction(async (client) => {
      await client.query(
        `INSERT INTO support.exceptional_refunds (refund_id, order_id, amount_vnd, reason, requested_by, status, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7)`,
        [refund.refundId, refund.orderId, refund.amountVnd, refund.reason, refund.requestedBy, refund.status, refund.createdAt],
      );
      return this.makerChecker.createApprovalRequest(approvalRequest, client);
    });
  }

  private async find(refundId: string): Promise<ExceptionalRefund> {
    const [refund] = await this.load('refund_id', refundId);
    if (!refund) throw new NotFoundException(`Refund ${refundId} was not found`);
    return refund;
  }

  private async load(column: 'order_id' | 'refund_id', value: string): Promise<ExceptionalRefund[]> {
    const db = this.database();
    if (!db) {
      const key = column === 'order_id' ? 'orderId' : 'refundId';
      return Array.from(this.refunds.values()).filter((refund) => refund[key] === value).reverse();
    }
    const result = await db.query(
      `SELECT * FROM support.exceptional_refunds WHERE ${column} = $1 ORDER BY created_at DESC`,
      [value],
    );
    return result.rows.map((row) => ({
      refundId: row.refund_id,
      orderId: row.order_id,
      amountVnd: Number(row.amount_vnd),
      reason: row.reason,
      requestedBy: row.requested_by,
      status: row.status,
      paidBy: row.paid_by ?? undefined,
      createdAt: new Date(row.created_at).toISOString(),
      paidAt: row.paid_at ? new Date(row.paid_at).toISOString() : undefined,
    }));
  }

  private async move(
    refundId: string,
    from: ExceptionalRefundStatus,
    to: ExceptionalRefundStatus,
    paidBy?: string,
  ): Promise<boolean> {
    const db = this.database();
    if (!db) {
      const current = this.refunds.get(refundId);
      if (current?.status !== from) return false;
      this.refunds.set(refundId, {
        ...current,
        status: to,
        ...(paidBy ? { paidBy, paidAt: new Date().toISOString() } : {}),
      });
      return true;
    }
    const result = await db.query(
      `UPDATE support.exceptional_refunds
       SET status = $3, paid_by = $4, paid_at = $5
       WHERE refund_id = $1 AND status = $2
       RETURNING refund_id`,
      [refundId, from, to, paidBy ?? null, paidBy ? new Date().toISOString() : null],
    );
    return result.rows.length > 0;
  }
}
