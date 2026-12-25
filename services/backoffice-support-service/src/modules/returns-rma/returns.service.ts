import {
  BadRequestException,
  ConflictException,
  ForbiddenException,
  Injectable,
  NotFoundException,
  OnModuleInit,
  ServiceUnavailableException,
} from '@nestjs/common';
import { CreateReturnRequestDto } from './create-return.dto';
import { DatabaseService } from '../../database/database.service';
import { PaymentClient } from './payment.client';
import { ExchangeRefused, OrderClient, ParcelDetail } from './order.client';
import { MakerCheckerPolicyService } from '../../common/guards/maker-checker.guard';
import { resolveInternalServiceToken } from '../../common/guards/jwt-auth.guard';
import { PoolClient } from 'pg';
import { priceDecision } from './refund-math';
import { lockOrder, refreshCeilings, reserveCeiling } from './return-ceiling';
import { outboundSignal } from '../../common/http/outbound-timeout';

export interface OrderLineCeiling {
  orderId: string;
  skuId: string;
  customerId?: string;
  warehouseId?: string;
  deliveredQty: number;
  allocatedUnitPaidVnd: number;
  lineQuantity?: number;
  lineNetVnd?: number;
  shippingFeeVnd: number;
  deliveredAt: string;
}

export interface ReturnCaseLine {
  skuId: string;
  skuName: string;
  quantity: number;
  receivedQuantity: number;
  qcPassedQuantity: number;
  qcFailedQuantity: number;
  acceptedQuantity: number;
  lineQuantity: number;
  lineNetVnd: number;
  allocatedUnitPaidVnd: number;
}

export interface ReturnCaseRecord {
  returnId: string;
  orderId: string;
  customerId: string;
  warehouseId: string;
  status:
    | 'REQUESTED'
    | 'APPROVED'
    | 'RECEIVED'
    | 'QC_PASSED'
    | 'QC_FAILED'
    | 'REFUND_PENDING'
    | 'REFUNDED'
    | 'REJECTED';
  reason: string;
  items: ReturnCaseLine[];
  refundableAmountVnd: number;
  shippingRefundVnd: number;
  refund: {
    amountVnd: number;
    goodsVnd: number;
    shippingVnd: number;
    status: 'PENDING' | 'COMPLETED';
  } | null;
  isExchange: boolean;
  linkedOrderId?: string;
  customerNote?: string;
  rejectionNote: string;
  sellerFault: boolean;
  decidedBy?: string;
  decidedAt?: string;
  orderUnits: number;
  orderShippingFeeVnd: number;
  createdAt: string;
  updatedAt: string;
  timeline: Array<{
    status?: string;
    at: string;
    actor: string;
    note: string;
  }>;
}

export interface RefundDecision {
  lines: Array<{ skuId: string; acceptedQuantity: number }>;
  sellerFault: boolean;
  note?: string;
}

export interface ExchangeRequest {
  lines: Array<{ skuId: string; replacementSkuId: string }>;
  sellerFault: boolean;
}

const EXCHANGE_PAYMENT_METHOD = 'EXCHANGE';
const UNDELIVERED_REASON = 'UNDELIVERED';
const WITH_CARRIER = ['HANDED_OVER', 'IN_TRANSIT', 'DELIVERY_FAILED', 'RETURN_TO_SENDER'];

interface QueryRunner {
  query(text: string, params?: unknown[]): Promise<{ rows: Record<string, any>[] }>;
}

const DEFAULT_RETURN_WAREHOUSE = 'WH-HCM-01';
const SEVEN_DAYS_MS = 7 * 24 * 60 * 60 * 1000;
const APPROVAL_FREE_REFUND_VND = 500_000;

@Injectable()
export class ReturnsRmaService implements OnModuleInit {
  private readonly ceilings = new Map<string, OrderLineCeiling>();
  private readonly orderedQuantities = new Map<string, number>();
  private readonly returnCases = new Map<string, ReturnCaseRecord>();
  private readonly openRequests = new Map<string, Promise<unknown>>();

  constructor(
    private readonly db: DatabaseService,
    private readonly paymentClient: PaymentClient,
    private readonly makerChecker: MakerCheckerPolicyService,
    private readonly orderClient: OrderClient = new OrderClient(),
  ) {}

  async onModuleInit(): Promise<void> {
    await this.ensureHydrated();
  }

  private dbReady(): boolean {
    if (!this.db) return false;
    // DatabaseService always initializes a Pool on module init; only query it in Nest runtime when DATABASE_URL_SUPPORT is configured.
    if (typeof (this.db as any).getPool === 'function') {
      return Boolean(process.env.DATABASE_URL_SUPPORT && (this.db as any).getPool());
    }
    return true;
  }

  async ensureHydrated(): Promise<void> {
    if (!this.dbReady()) return;
    for (const record of await this.loadCases()) {
      this.returnCases.set(record.returnId, record);
    }
  }

  private async reload(returnId: string): Promise<void> {
    if (!this.dbReady()) return;
    for (const record of await this.loadCases({ returnId })) {
      this.returnCases.set(record.returnId, record);
    }
  }

  private async loadCases(
    filter: { returnId?: string; orderId?: string } = {},
    runner: QueryRunner = this.db,
  ): Promise<ReturnCaseRecord[]> {
    const column = filter.returnId ? 'rma_id' : filter.orderId ? 'order_id' : '';
    const reqRes = await runner.query(
      `SELECT rma_id, order_id, customer_id, warehouse_id, reason, status,
              refundable_amount_vnd, shipping_refund_vnd, is_exchange, linked_order_id, notes,
              customer_note, created_at, updated_at, seller_fault, decided_by, decided_at,
              order_units, order_shipping_fee_vnd
       FROM support.rma_requests
       ${column ? `WHERE ${column} = $1` : ''}
       ORDER BY created_at DESC`,
      column ? [filter.returnId ?? filter.orderId] : [],
    );
    if (!reqRes.rows || reqRes.rows.length === 0) return [];

    const rmaIds = reqRes.rows.map((r: any) => String(r.rma_id));
    const itemRes = await runner.query(
      `SELECT rma_id, sku_id, sku_name, quantity, unit_paid_vnd, qc_status,
              received_qty, qc_passed_qty, qc_failed_qty, accepted_qty, line_quantity, line_net_vnd
       FROM support.rma_items
       WHERE rma_id = ANY($1)`,
      [rmaIds],
    );
    const tlRes = await runner.query(
      `SELECT rma_id, status, actor, note, created_at
       FROM support.rma_timeline
       WHERE rma_id = ANY($1)
       ORDER BY created_at ASC, id ASC`,
      [rmaIds],
    );

    const itemsByRma = new Map<string, ReturnCaseLine[]>();
    for (const row of itemRes.rows || []) {
      const rmaId = String(row.rma_id);
      const list = itemsByRma.get(rmaId) || [];
      const qty = Number(row.quantity);
      const qc = String(row.qc_status || 'PENDING');
      const receivedQty = Number(row.received_qty ?? (qc !== 'PENDING' ? qty : 0));
      const qcPassedQty = Number(row.qc_passed_qty ?? (qc === 'PASS' ? qty : 0));
      const qcFailedQty = Number(row.qc_failed_qty ?? (qc === 'FAIL' ? qty : 0));
      list.push({
        skuId: String(row.sku_id),
        skuName: String(row.sku_name || row.sku_id),
        quantity: qty,
        receivedQuantity: receivedQty,
        qcPassedQuantity: qcPassedQty,
        qcFailedQuantity: qcFailedQty,
        acceptedQuantity: Number(row.accepted_qty ?? 0),
        lineQuantity: Number(row.line_quantity ?? 0),
        lineNetVnd: Number(row.line_net_vnd ?? 0),
        allocatedUnitPaidVnd: Number(row.unit_paid_vnd),
      });
      itemsByRma.set(rmaId, list);
    }

    const tlByRma = new Map<string, ReturnCaseRecord['timeline']>();
    for (const row of tlRes.rows || []) {
      const rmaId = String(row.rma_id);
      const list = tlByRma.get(rmaId) || [];
      list.push({
        status: String(row.status || ''),
        at: new Date(row.created_at).toISOString(),
        actor: String(row.actor),
        note: String(row.note || ''),
      });
      tlByRma.set(rmaId, list);
    }

    return reqRes.rows.map((row): ReturnCaseRecord => {
      const rmaId = String(row.rma_id);
      const items = itemsByRma.get(rmaId) || [];
      const refundTotal = Number(row.refundable_amount_vnd);
      const shippingRefund = Number(row.shipping_refund_vnd);
      const status = String(row.status) as ReturnCaseRecord['status'];
      return {
        returnId: rmaId,
        orderId: String(row.order_id),
        customerId: String(row.customer_id),
        warehouseId: String(row.warehouse_id || 'WH-HCM-01'),
        status,
        reason: String(row.reason),
        items,
        refundableAmountVnd: refundTotal,
        shippingRefundVnd: shippingRefund,
        refund:
          status === 'REJECTED'
            ? null
            : {
                amountVnd: refundTotal,
                goodsVnd: Math.max(0, refundTotal - shippingRefund),
                shippingVnd: shippingRefund,
                status: status === 'REFUNDED' ? 'COMPLETED' : 'PENDING',
              },
        isExchange: Boolean(row.is_exchange),
        ...(row.linked_order_id ? { linkedOrderId: String(row.linked_order_id) } : {}),
        ...(row.customer_note ? { customerNote: String(row.customer_note) } : {}),
        rejectionNote: String(row.notes || ''),
        sellerFault: Boolean(row.seller_fault),
        ...(row.decided_by ? { decidedBy: String(row.decided_by) } : {}),
        ...(row.decided_at ? { decidedAt: new Date(row.decided_at).toISOString() } : {}),
        orderUnits: Number(row.order_units ?? 0),
        orderShippingFeeVnd: Number(row.order_shipping_fee_vnd ?? 0),
        createdAt: new Date(row.created_at).toISOString(),
        updatedAt: new Date(row.updated_at).toISOString(),
        timeline: tlByRma.get(rmaId) || [],
      };
    });
  }

  private async hydrateCeilingsFromOrderServices(
    orderId: string,
    authHeader?: string,
    callerCustomerId?: string,
  ): Promise<Map<number, string>> {
    const orderUrl = process.env.ORDER_SERVICE_URL?.replace(/\/$/, '');
    const fulfillmentUrl = process.env.FULFILLMENT_SERVICE_URL?.replace(/\/$/, '');
    if (!orderUrl || !fulfillmentUrl) return new Map();

    const headers: Record<string, string> = {};
    if (authHeader) {
      headers.Authorization = authHeader;
    }

    const [orderRes, trackingRes] = await Promise.all([
      fetch(`${orderUrl}/api/v1/orders/${encodeURIComponent(orderId)}`, { headers, signal: outboundSignal() }),
      fetch(`${fulfillmentUrl}/api/v1/shipments/internal/orders/${encodeURIComponent(orderId)}`, {
        headers: { 'X-Internal-Token': resolveInternalServiceToken(false) },
        signal: outboundSignal(),
      }),
    ]);

    if (orderRes.status === 404 || orderRes.status === 403 || trackingRes.status === 404 || trackingRes.status === 403) {
      throw new NotFoundException(`Order ${orderId} was not found for this account`);
    }
    if (!orderRes.ok || !trackingRes.ok) {
      throw new ServiceUnavailableException('The order could not be verified with the order and fulfillment services');
    }

    const orderJson = (await orderRes.json()) as {
      data?: {
        customerId?: string;
        userId?: string;
        warehouseId?: string;
        shippingFeeVnd?: number;
        totalPayableVnd?: number;
        payment?: { capturedAmountVnd?: number };
        paymentMethod?: string;
        items?: Array<{
          skuId?: string;
          skuName?: string;
          quantity?: number;
          unitPriceVnd?: number;
          lineDiscountVnd?: number;
          allocatedUnitPaidVnd?: number;
        }>;
      };
    };
    const { data: parcels } = (await trackingRes.json()) as {
      data?: Array<{
        parcelIndex?: number;
        warehouseId: string;
        deliveredAt?: string;
        returnWindowEndsAt?: string;
        items: Array<{ skuId: string; deliveredQuantity: number }>;
      }>;
    };

    const orderData = orderJson.data;
    if (!orderData?.items || !Array.isArray(parcels)) {
      throw new ServiceUnavailableException(`Incomplete order or shipment data for order ${orderId}`);
    }
    const orderOwner = orderData.customerId || orderData.userId || callerCustomerId;
    if (callerCustomerId && orderOwner !== callerCustomerId) {
      throw new ForbiddenException('The order belongs to a different customer');
    }
    if (orderData.paymentMethod === EXCHANGE_PAYMENT_METHOD) {
      throw new ConflictException('A replacement order cannot be returned; contact support');
    }

    const ordered = new Map(orderData.items.map((item) => [item.skuId, item]));
    this.orderedQuantities.set(orderId, orderData.items.reduce((total, item) => total + (item.quantity ?? 0), 0));
    const activeCeilings = new Map<string, OrderLineCeiling>();
    const parcelWarehouses = new Map<number, string>();
    for (const parcel of parcels) {
      if (!parcel.deliveredAt || !parcel.warehouseId) continue;
      const deliveredAt = Date.parse(parcel.deliveredAt);
      const endsAt = parcel.returnWindowEndsAt
        ? Date.parse(parcel.returnWindowEndsAt)
        : deliveredAt + SEVEN_DAYS_MS;
      if (!Number.isFinite(endsAt) || Date.now() > endsAt) continue;
      if (parcel.parcelIndex !== undefined) parcelWarehouses.set(parcel.parcelIndex, parcel.warehouseId);
      for (const item of parcel.items) {
        const orderLine = ordered.get(item.skuId);
        if (!orderLine || item.deliveredQuantity <= 0) continue;
        const key = this.ceilingKey(orderId, item.skuId, parcel.warehouseId);
        const current = activeCeilings.get(key);
        if (current) {
          current.deliveredQty += item.deliveredQuantity;
          continue;
        }
        activeCeilings.set(key, {
          orderId,
          skuId: item.skuId,
          customerId: orderOwner,
          warehouseId: parcel.warehouseId,
          deliveredQty: item.deliveredQuantity,
          allocatedUnitPaidVnd: Number(orderLine.allocatedUnitPaidVnd ?? 0),
          ...(orderLine.unitPriceVnd !== undefined && orderLine.quantity
            ? {
                lineQuantity: orderLine.quantity,
                lineNetVnd: orderLine.unitPriceVnd * orderLine.quantity - (orderLine.lineDiscountVnd ?? 0),
              }
            : {}),
          shippingFeeVnd: Number(orderData.shippingFeeVnd ?? 0),
          deliveredAt: parcel.deliveredAt,
        });
      }
    }

    for (const [key, ceiling] of this.ceilings) {
      if (ceiling.orderId === orderId) this.ceilings.delete(key);
    }
    for (const ceiling of activeCeilings.values()) this.seedCeiling(ceiling);

    const captured = Number(orderData.payment?.capturedAmountVnd ?? orderData.totalPayableVnd ?? 0);
    if (captured > 0 && !this.paymentClient.getSummary(orderId)) {
      this.paymentClient.setSummary(orderId, {
        capturedAmount: captured,
        refundedAmount: 0,
        refundPending: 0,
      });
    }
    return parcelWarehouses;
  }

  private ceilingKey(orderId: string, skuId: string, warehouseId = DEFAULT_RETURN_WAREHOUSE): string {
    return JSON.stringify([orderId, skuId, warehouseId]);
  }

  seedCeiling(ceiling: OrderLineCeiling): void {
    const warehouseId = ceiling.warehouseId || DEFAULT_RETURN_WAREHOUSE;
    this.ceilings.set(this.ceilingKey(ceiling.orderId, ceiling.skuId, warehouseId), { ...ceiling, warehouseId });
  }

  getCeiling(orderId: string, skuId: string, warehouseId = DEFAULT_RETURN_WAREHOUSE): OrderLineCeiling | undefined {
    return this.ceilings.get(this.ceilingKey(orderId, skuId, warehouseId));
  }

  /**
   * Tạo yêu cầu trả hàng (RMA) tuân thủ B06, P07, P09, P11, I07 & SC07:
   * 1. Kiểm tra thời hạn 7 ngày từ ngày giao hàng.
   * 2. Kiểm tra bất biến I07: Số lượng trả không vượt quá delivered_qty - accepted - open.
   * 3. Giữ hạn mức số lượng (returnOpenQty += quantity).
   * 4. Tính toán số tiền hoàn dựa trên allocatedUnitPaidVnd lúc mua (P09 vs P11).
   */
  async openRmaRequest(
    dto: CreateReturnRequestDto,
    customerId = 'cust-default',
    authHeader?: string,
  ): Promise<ReturnCaseRecord> {
    await this.ensureHydrated();
    const rmaId = dto.rmaId || `RET-${Date.now()}-${Math.floor(Math.random() * 10000)}`;
    if (this.returnCases.has(rmaId)) {
      return this.returnCases.get(rmaId)!;
    }

    if (!dto.lines || dto.lines.length === 0) {
      throw new ConflictException('A return request needs at least one item');
    }

    const requestedBySku = new Map(dto.lines.map((line) => [line.skuId, line.quantity]));
    if (requestedBySku.size !== dto.lines.length) {
      throw new BadRequestException('Each SKU may appear only once in a return request');
    }

    const usesLiveShipments = Boolean(process.env.ORDER_SERVICE_URL && process.env.FULFILLMENT_SERVICE_URL);
    const parcels = usesLiveShipments
      ? await this.hydrateCeilingsFromOrderServices(dto.orderId, authHeader, customerId)
      : new Map<number, string>();
    const pending = this.openRequests.get(dto.orderId) ?? Promise.resolve();
    const request = pending
      .catch(() => undefined)
      .then(() => this.createRmaRecord(dto, customerId, rmaId, usesLiveShipments, parcels));
    this.openRequests.set(dto.orderId, request);
    try {
      return await request;
    } finally {
      if (this.openRequests.get(dto.orderId) === request) {
        this.openRequests.delete(dto.orderId);
      }
    }
  }

  private async createRmaRecord(
    dto: CreateReturnRequestDto,
    customerId: string,
    rmaId: string,
    usesLiveShipments: boolean,
    parcels: Map<number, string>,
  ): Promise<ReturnCaseRecord> {
    const replay = this.returnCases.get(rmaId);
    if (replay) return replay;
    const requestedWarehouse = dto.parcelIndex !== undefined ? parcels.get(dto.parcelIndex) : undefined;
    if (usesLiveShipments && dto.parcelIndex !== undefined && !requestedWarehouse) {
      throw new ConflictException('The selected parcel has no eligible delivery');
    }

    const orderCeilings = Array.from(this.ceilings.values()).filter((ceiling) => ceiling.orderId === dto.orderId);
    const candidates = new Set(requestedWarehouse
      ? [requestedWarehouse]
      : orderCeilings.map((ceiling) => ceiling.warehouseId || DEFAULT_RETURN_WAREHOUSE));
    for (const line of dto.lines) {
      if (!Number.isSafeInteger(line.quantity) || line.quantity < 1) {
        throw new BadRequestException('Return quantities must be positive integers');
      }
      const skuCeilings = orderCeilings.filter((ceiling) => ceiling.skuId === line.skuId);
      if (skuCeilings.some((ceiling) => ceiling.customerId && ceiling.customerId !== customerId)) {
        throw new ForbiddenException('The order belongs to a different customer');
      }
      for (const warehouse of candidates) {
        const ceiling = this.getCeiling(dto.orderId, line.skuId, warehouse);
        const withinWindow = ceiling && (usesLiveShipments || Date.now() - Date.parse(ceiling.deliveredAt) <= SEVEN_DAYS_MS);
        if (!ceiling || !withinWindow || line.quantity > ceiling.deliveredQty - this.heldQuantity(dto.orderId, line.skuId, warehouse)) {
          candidates.delete(warehouse);
        }
      }
    }
    const warehouseId = Array.from(candidates).sort()[0];
    if (!warehouseId) {
      throw new ConflictException('Return quantities exceed eligible delivery at a single warehouse (I07)');
    }

    let goodsRefundVnd = 0;
    const items: ReturnCaseLine[] = [];
    for (const line of dto.lines) {
      const ceiling = this.getCeiling(dto.orderId, line.skuId, warehouseId)!;
      goodsRefundVnd += line.quantity * ceiling.allocatedUnitPaidVnd;
      items.push({
        skuId: line.skuId,
        skuName: line.skuName || line.skuId,
        quantity: line.quantity,
        receivedQuantity: 0,
        qcPassedQuantity: 0,
        qcFailedQuantity: 0,
        acceptedQuantity: 0,
        lineQuantity: ceiling.lineQuantity ?? 0,
        lineNetVnd: ceiling.lineNetVnd ?? 0,
        allocatedUnitPaidVnd: ceiling.allocatedUnitPaidVnd,
      });
    }

    const orderUnits = this.orderedQuantities.get(dto.orderId)
      ?? orderCeilings.reduce((total, ceiling) => total + ceiling.deliveredQty, 0);
    const orderShippingFeeVnd = this.getCeiling(dto.orderId, dto.lines[0].skuId, warehouseId)?.shippingFeeVnd ?? 0;

    const nowIso = new Date().toISOString();

    const record: ReturnCaseRecord = {
      returnId: rmaId,
      orderId: dto.orderId,
      customerId,
      warehouseId,
      status: 'REQUESTED',
      reason: dto.reason,
      items,
      refundableAmountVnd: goodsRefundVnd,
      shippingRefundVnd: 0,
      sellerFault: false,
      orderUnits,
      orderShippingFeeVnd,
      refund: {
        amountVnd: goodsRefundVnd,
        goodsVnd: goodsRefundVnd,
        shippingVnd: 0,
        status: 'PENDING',
      },
      isExchange: Boolean(dto.isExchange),
      ...(dto.notes?.trim() ? { customerNote: dto.notes.trim() } : {}),
      rejectionNote: '',
      createdAt: nowIso,
      updatedAt: nowIso,
      timeline: [
        {
          at: nowIso,
          actor: customerId,
          note: `Customer opened a return request (${dto.reason}): ${items.map((i) => `${i.quantity}x ${i.skuId}`).join(', ')}. Estimated refund: ${goodsRefundVnd.toLocaleString('en-US')} VND`,
        },
      ],
    };

    const stored = await this.insertRma(record);
    this.returnCases.set(rmaId, stored);

    return stored;
  }

  private heldQuantity(orderId: string, skuId: string, warehouseId: string): number {
    return this.listReturns({ orderId, warehouseId })
      .filter((record) => record.status !== 'REJECTED' && record.reason !== UNDELIVERED_REASON)
      .flatMap((record) => record.items.map((item) => ({ item, refunded: record.status === 'REFUNDED' })))
      .filter(({ item }) => item.skuId === skuId)
      .reduce((total, { item, refunded }) => total + (refunded ? item.acceptedQuantity : item.quantity), 0);
  }

  private async insertRma(record: ReturnCaseRecord): Promise<ReturnCaseRecord> {
    if (!this.dbReady()) return record;
    return this.db.transaction(async (client) => {
      await lockOrder(client, record.orderId);
      const [existing] = await this.loadCases({ returnId: record.returnId }, client);
      if (existing) return existing;
      for (const item of record.items) {
        await reserveCeiling(client, {
          orderId: record.orderId,
          skuId: item.skuId,
          warehouseId: record.warehouseId,
          quantity: item.quantity,
          deliveredQty: this.getCeiling(record.orderId, item.skuId, record.warehouseId)!.deliveredQty,
          unitPaidVnd: item.allocatedUnitPaidVnd,
        });
      }
      await this.writeRma(client, record, record.timeline[0]);
      await refreshCeilings(client, record.orderId);
      return record;
    });
  }

  private async persistRma(
    record: ReturnCaseRecord,
    timelineEntry?: { status?: string; actor: string; note: string; at: string },
    expectedStatus?: ReturnCaseRecord['status'],
  ): Promise<void> {
    if (!this.dbReady()) return;
    await this.db.transaction(async (client) => {
      await lockOrder(client, record.orderId);
      await this.writeRma(client, record, timelineEntry, expectedStatus);
      await refreshCeilings(client, record.orderId);
    });
  }

  private async writeRma(
    client: PoolClient,
    record: ReturnCaseRecord,
    timelineEntry?: { status?: string; actor: string; note: string; at: string },
    expectedStatus?: ReturnCaseRecord['status'],
    expectedDecided = Boolean(record.decidedAt),
  ): Promise<void> {
    const result = await client.query(
      `INSERT INTO support.rma_requests (
        rma_id, order_id, customer_id, warehouse_id, reason, status,
        refundable_amount_vnd, shipping_refund_vnd, is_exchange, linked_order_id, notes, customer_note, created_at, updated_at,
        seller_fault, decided_by, decided_at, order_units, order_shipping_fee_vnd
      ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $17, $18, $19, $20, $21)
      ON CONFLICT (rma_id) DO UPDATE SET
        status = EXCLUDED.status,
        refundable_amount_vnd = EXCLUDED.refundable_amount_vnd,
        shipping_refund_vnd = EXCLUDED.shipping_refund_vnd,
        is_exchange = EXCLUDED.is_exchange,
        linked_order_id = EXCLUDED.linked_order_id,
        notes = EXCLUDED.notes,
        customer_note = COALESCE(EXCLUDED.customer_note, support.rma_requests.customer_note),
        updated_at = EXCLUDED.updated_at,
        seller_fault = EXCLUDED.seller_fault,
        decided_by = EXCLUDED.decided_by,
        decided_at = EXCLUDED.decided_at
      WHERE $15::text IS NULL OR (
        support.rma_requests.status = $15
        AND support.rma_requests.linked_order_id IS NULL
        AND (support.rma_requests.decided_at IS NOT NULL) = $16
      )`,
      [
        record.returnId,
        record.orderId,
        record.customerId,
        record.warehouseId,
        record.reason,
        record.status,
        record.refundableAmountVnd,
        record.shippingRefundVnd,
        record.isExchange,
        record.linkedOrderId || null,
        record.rejectionNote || null,
        record.customerNote || null,
        record.createdAt,
        record.updatedAt,
        expectedStatus ?? null,
        expectedDecided,
        record.sellerFault,
        record.decidedBy ?? null,
        record.decidedAt ?? null,
        record.orderUnits,
        record.orderShippingFeeVnd,
      ],
    );
    if (expectedStatus && result.rowCount !== 1) {
      throw new ConflictException('The return status changed before the operation could be saved');
    }

    for (const item of record.items) {
      const qcStatus =
        item.qcPassedQuantity > 0 ? 'PASS' : item.qcFailedQuantity > 0 ? 'FAIL' : 'PENDING';
      await client.query(
        `INSERT INTO support.rma_items (
          rma_id, sku_id, sku_name, quantity, unit_paid_vnd, qc_status, received_qty, qc_passed_qty, qc_failed_qty,
          accepted_qty, line_quantity, line_net_vnd
        ) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
        ON CONFLICT (rma_id, sku_id) DO UPDATE SET
          qc_status = EXCLUDED.qc_status,
          received_qty = EXCLUDED.received_qty,
          qc_passed_qty = EXCLUDED.qc_passed_qty,
          qc_failed_qty = EXCLUDED.qc_failed_qty,
          accepted_qty = EXCLUDED.accepted_qty`,
        [
          record.returnId,
          item.skuId,
          item.skuName,
          item.quantity,
          item.allocatedUnitPaidVnd,
          qcStatus,
          item.receivedQuantity,
          item.qcPassedQuantity,
          item.qcFailedQuantity,
          item.acceptedQuantity,
          item.lineQuantity,
          item.lineNetVnd,
        ],
      );
    }

    if (timelineEntry) {
      await client.query(
        `INSERT INTO support.rma_timeline (rma_id, status, actor, note, created_at)
         VALUES ($1, $2, $3, $4, $5)`,
        [
          record.returnId,
          timelineEntry.status || record.status,
          timelineEntry.actor,
          timelineEntry.note,
          timelineEntry.at,
        ],
      );
    }
  }

  getReturn(returnId: string): ReturnCaseRecord {
    const record = this.returnCases.get(returnId);
    if (!record) {
      throw new NotFoundException(`Return ${returnId} was not found`);
    }
    return record;
  }

  listReturns(filter: {
    orderId?: string;
    customerId?: string;
    status?: string;
    warehouseId?: string;
  }): ReturnCaseRecord[] {
    let result = Array.from(this.returnCases.values());

    if (filter.orderId) {
      result = result.filter((r) => r.orderId === filter.orderId);
    }
    if (filter.customerId) {
      result = result.filter((r) => r.customerId === filter.customerId);
    }
    if (filter.status) {
      result = result.filter((r) => r.status === filter.status);
    }
    if (filter.warehouseId) {
      result = result.filter((r) => r.warehouseId === filter.warehouseId);
    }

    return result.sort(
      (a, b) => new Date(b.createdAt).getTime() - new Date(a.createdAt).getTime(),
    );
  }

  /**
   * Hỗ trợ phê duyệt hồ sơ trả hàng bởi CSKH
   */
  async approveReturn(returnId: string, actor: string): Promise<ReturnCaseRecord> {
    await this.reload(returnId);
    const current = this.getReturn(returnId);
    if (current.status !== 'REQUESTED') {
      throw new ConflictException(`A return in status ${current.status} cannot be approved`);
    }

    const record = structuredClone(current);
    const nowIso = new Date().toISOString();
    record.status = 'APPROVED';
    record.updatedAt = nowIso;
    record.timeline.push({
      at: nowIso,
      actor,
      note: 'Support approved the return request; waiting for the customer to send the parcel.',
    });

    return this.persistTransition(record, current.status);
  }

  private async syncInventoryReturnStep(
    path: '/api/v1/inventory/returns/receive' | '/api/v1/inventory/returns/qc-pass' | '/api/v1/inventory/returns/qc-fail',
    returnId: string,
    warehouseId: string,
    skuId: string,
    quantity: number,
  ): Promise<void> {
    const baseUrl = process.env.INVENTORY_SERVICE_URL?.trim().replace(/\/$/, '');
    if (!baseUrl) return;

    let token = '';
    try {
      token = resolveInternalServiceToken(false);
    } catch {
      token = process.env.INTERNAL_SERVICE_TOKEN || '';
    }
    if (!token) {
      throw new ServiceUnavailableException(
        'INTERNAL_SERVICE_TOKEN is required for inventory return sync',
      );
    }

    const res = await fetch(`${baseUrl}${path}`, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Internal-Token': token,
        'Idempotency-Key': encodeURIComponent(JSON.stringify([returnId, path, skuId])),
      },
      body: JSON.stringify({ warehouseId, skuId, quantity }),
      signal: outboundSignal(),
    });
    if (!res.ok) {
      const json = (await res.json().catch(() => ({}))) as { message?: string };
      throw new ConflictException(
        json.message || `Inventory service ${path} failed with ${res.status}`,
      );
    }
  }

  /**
   * Kho tiếp nhận kiện hàng trả (SC07: OnHand +qty, Unsellable +qty, Available giữ nguyên)
   */
  async receiveRma(returnId: string, actor: string): Promise<ReturnCaseRecord> {
    await this.reload(returnId);
    const current = this.getReturn(returnId);
    const expectedStatus = current.status;
    const record = structuredClone(current);
    if (!['REQUESTED', 'APPROVED'].includes(record.status)) {
      throw new ConflictException(`A return in status ${record.status} cannot be received`);
    }

    for (const item of record.items) {
      await this.syncInventoryReturnStep(
        '/api/v1/inventory/returns/receive',
        returnId,
        record.warehouseId,
        item.skuId,
        item.quantity,
      );
    }

    const nowIso = new Date().toISOString();
    record.status = 'RECEIVED';
    record.updatedAt = nowIso;

    for (const item of record.items) {
      item.receivedQuantity = item.quantity;
    }

    record.timeline.push({
      at: nowIso,
      actor,
      note: `The warehouse received the returned parcel. Stock is waiting for inspection (Unsellable +${record.items.map((i) => i.quantity).reduce((a, b) => a + b, 0)}).`,
    });

    return this.persistTransition(record, expectedStatus);
  }

  /**
   * Kho thẩm định chất lượng QC (SC07: Đạt -> Unsellable -qty, Available +qty)
   */
  async submitQcResult(
    returnId: string,
    results: Array<{ skuId: string; passedQuantity: number; failedQuantity: number }>,
    actor: string,
  ): Promise<ReturnCaseRecord> {
    await this.reload(returnId);
    const current = this.getReturn(returnId);
    const record = structuredClone(current);
    if (record.status !== 'RECEIVED') {
      throw new ConflictException(`QC results can only be recorded for a received return (current status: ${record.status})`);
    }

    if (!Array.isArray(results) || results.length === 0) {
      throw new BadRequestException('QC results for the returned items are missing');
    }

    const bySku = new Map<string, { passedQuantity: number; failedQuantity: number }>();
    for (const res of results) {
      if (!res?.skuId || bySku.has(res.skuId)) {
        throw new BadRequestException(`Duplicate QC data or missing skuId (${res?.skuId || ''})`);
      }
      const item = record.items.find((i) => i.skuId === res.skuId);
      if (!item) {
        throw new BadRequestException(`SKU ${res.skuId} is not part of return ${returnId}`);
      }
      const passed = Number(res.passedQuantity);
      const failed = Number(res.failedQuantity);
      if (
        !Number.isInteger(passed) ||
        !Number.isInteger(failed) ||
        passed < 0 ||
        failed < 0 ||
        passed + failed !== item.quantity
      ) {
        throw new BadRequestException(
          `Invalid QC quantities for ${item.skuId}: passed (${passed}) + failed (${failed}) must equal ${item.quantity}`,
        );
      }
      bySku.set(res.skuId, { passedQuantity: passed, failedQuantity: failed });
    }

    for (const item of record.items) {
      if (!bySku.has(item.skuId)) {
        throw new BadRequestException(`QC result for SKU ${item.skuId} is missing`);
      }
    }

    for (const item of record.items) {
      const res = bySku.get(item.skuId)!;
      await this.syncInventoryReturnStep(
        '/api/v1/inventory/returns/qc-pass',
        returnId,
        record.warehouseId,
        item.skuId,
        res.passedQuantity,
      );
      if (res.failedQuantity > 0) {
        await this.syncInventoryReturnStep(
          '/api/v1/inventory/returns/qc-fail',
          returnId,
          record.warehouseId,
          item.skuId,
          res.failedQuantity,
        );
      }
    }

    let totalPassed = 0;
    let totalFailed = 0;

    for (const item of record.items) {
      const res = bySku.get(item.skuId)!;
      item.qcPassedQuantity = res.passedQuantity;
      item.qcFailedQuantity = res.failedQuantity;
      totalPassed += res.passedQuantity;
      totalFailed += res.failedQuantity;
    }

    const nowIso = new Date().toISOString();
    record.updatedAt = nowIso;

    if (totalPassed > 0) {
      record.status = 'QC_PASSED';
      record.timeline.push({
        at: nowIso,
        actor,
        note: `QC complete: ${totalPassed} units can be resold, ${totalFailed} units failed. Waiting for the refund decision.`,
      });
    } else {
      record.status = 'QC_FAILED';
      record.timeline.push({
        at: nowIso,
        actor,
        note: `QC complete. All ${totalFailed} units failed inspection.`,
      });
    }

    return this.persistTransition(record, 'RECEIVED');
  }

  async decideRefund(returnId: string, decision: RefundDecision, actor: string): Promise<ReturnCaseRecord> {
    await this.releaseCancelledExchange(returnId);
    const current = this.getReturn(returnId);
    this.assertDecidable(current);
    const accepted = this.acceptedBySku(current, decision);

    if (!this.dbReady()) {
      const next = this.withDecision(current, this.listReturns({ orderId: current.orderId }), accepted, decision, actor);
      this.returnCases.set(returnId, next);
      return next;
    }

    const next = await this.db.transaction(async (client) => {
      await lockOrder(client, current.orderId);
      const stored = await client.query(
        'SELECT status, decided_at, linked_order_id FROM support.rma_requests WHERE rma_id = $1 FOR UPDATE',
        [returnId],
      );
      const row = stored.rows[0];
      if (row?.status !== current.status || row.decided_at || row.linked_order_id) {
        throw new ConflictException('The return changed before the decision could be saved');
      }
      const others = await this.loadCases({ orderId: current.orderId }, client);
      const decided = this.withDecision(current, others, accepted, decision, actor);
      await this.writeRma(client, decided, decided.timeline[decided.timeline.length - 1], current.status, false);
      await refreshCeilings(client, current.orderId);
      return decided;
    });
    this.returnCases.set(returnId, next);
    return next;
  }

  private assertDecidable(record: ReturnCaseRecord): void {
    this.assertNotExchanged(record);
    if (record.decidedAt) {
      throw new ConflictException('The refund decision for this return is already final');
    }
    if (!['QC_PASSED', 'QC_FAILED'].includes(record.status)) {
      throw new ConflictException(`A refund decision needs a completed inspection (current status: ${record.status})`);
    }
  }

  private acceptedBySku(record: ReturnCaseRecord, decision: RefundDecision): Map<string, number> {
    const accepted = new Map(decision.lines.map((line) => [line.skuId, line.acceptedQuantity]));
    if (
      accepted.size !== decision.lines.length ||
      accepted.size !== record.items.length ||
      record.items.some((item) => !accepted.has(item.skuId))
    ) {
      throw new BadRequestException('List every returned SKU exactly once');
    }
    for (const item of record.items) {
      const units = accepted.get(item.skuId)!;
      if (!Number.isSafeInteger(units) || units < 0 || units > item.receivedQuantity) {
        throw new BadRequestException(`Accepted quantity for ${item.skuId} must be between 0 and ${item.receivedQuantity}`);
      }
      if (!decision.sellerFault && units > item.qcPassedQuantity) {
        throw new BadRequestException('Accept more than the passed units only when the seller was at fault');
      }
    }
    return accepted;
  }

  private withDecision(
    current: ReturnCaseRecord,
    orderReturns: ReturnCaseRecord[],
    accepted: ReadonlyMap<string, number>,
    decision: RefundDecision,
    actor: string,
  ): ReturnCaseRecord {
    const { goodsVnd, shippingVnd, units } = priceDecision(current, orderReturns, accepted, decision.sellerFault);
    const amountVnd = goodsVnd + shippingVnd;
    const note = decision.note?.trim() ?? '';
    const next = this.withStatus(
      current,
      units === 0 ? 'REJECTED' : current.status,
      actor,
      units === 0
        ? `No units accepted. ${note}`.trim()
        : `Refund decision: ${units} units accepted, ${amountVnd.toLocaleString('en-US')} VND.${note ? ` ${note}` : ''}`,
    );
    next.items = next.items.map((item) => ({ ...item, acceptedQuantity: accepted.get(item.skuId)! }));
    next.sellerFault = decision.sellerFault;
    next.decidedBy = actor;
    next.decidedAt = next.updatedAt;
    next.refundableAmountVnd = amountVnd;
    next.shippingRefundVnd = shippingVnd;
    next.refund = units === 0 ? null : { amountVnd, goodsVnd, shippingVnd, status: 'PENDING' };
    if (units === 0) next.rejectionNote = note || 'No units accepted after inspection';
    return next;
  }

  private async persistTransition(
    record: ReturnCaseRecord,
    expectedStatus: ReturnCaseRecord['status'],
  ): Promise<ReturnCaseRecord> {
    const current = this.getReturn(record.returnId);
    if ((!this.dbReady() && current.status !== expectedStatus) || current.linkedOrderId) {
      throw new ConflictException('The return changed before the operation could be saved');
    }
    await this.persistRma(record, record.timeline[record.timeline.length - 1], expectedStatus);
    this.returnCases.set(record.returnId, record);
    return record;
  }

  /**
   * Từ chối yêu cầu trả hàng -> nhả lại hạn mức returnOpenQty (I07 an toàn)
   */
  async rejectReturn(returnId: string, note: string, actor: string): Promise<ReturnCaseRecord> {
    await this.reload(returnId);
    const current = this.getReturn(returnId);
    if (['REFUNDED', 'REJECTED'].includes(current.status)) {
      throw new ConflictException(`The return is already closed with status ${current.status}`);
    }
    if (current.status === 'REFUND_PENDING') {
      throw new ConflictException('A refund is being paid for this return, so it can no longer be rejected');
    }
    this.assertNotExchanged(current);
    if (current.decidedAt) {
      throw new ConflictException('A refund decision was already made, so this return can no longer be rejected');
    }

    const record = structuredClone(current);
    const nowIso = new Date().toISOString();
    record.status = 'REJECTED';
    record.refund = null;
    record.rejectionNote = note;
    record.updatedAt = nowIso;
    record.timeline.push({
      at: nowIso,
      actor,
      note: `Request rejected: ${note}. The I07 return ceiling was released.`,
    });
    return this.persistTransition(record, current.status);
  }

  private assertNotExchanged(record: ReturnCaseRecord): void {
    if (record.linkedOrderId) {
      throw new ConflictException(
        `This return is linked to exchange order ${record.linkedOrderId}, so it can no longer be refunded or rejected`,
      );
    }
  }

  /**
   * Thực thi hoàn tiền tuân thủ I03 & SC08:
   * 1. Kiểm tra trạng thái hồ sơ.
   * 2. Khóa giữ trần hoàn tiền qua paymentClient.reserveRefundCeiling(orderId, refundableAmountVnd).
   * 3. Thực thi chuyển tiền qua paymentClient.executeRefundPayout(orderId, refundableAmountVnd).
   * 4. Cập nhật trạng thái REFUNDED và refund.status = 'COMPLETED'.
   */
  async disburseRefund(returnId: string, actor: string): Promise<ReturnCaseRecord> {
    await this.reload(returnId);
    const record = this.getReturn(returnId);
    if (record.refund?.status === 'COMPLETED' || record.status === 'REFUNDED') {
      await this.executeRefundApproval(returnId, record.refundableAmountVnd);
      throw new ConflictException('This return has already been refunded');
    }

    if (!['QC_PASSED', 'QC_FAILED', 'REFUND_PENDING'].includes(record.status)) {
      throw new ConflictException(
        `A refund can only be paid after QC has passed (current status: ${record.status})`,
      );
    }
    this.assertNotExchanged(record);
    if (!record.decidedAt) {
      throw new ConflictException('A refund decision is required before this return can be paid');
    }

    const amountVnd = record.refundableAmountVnd;
    const shippingVnd = record.shippingRefundVnd;
    const goodsVnd = amountVnd - shippingVnd;
    if (amountVnd <= 0) {
      throw new ConflictException('The refundable amount after QC must be greater than 0');
    }

    // Ngưỡng phê duyệt hoàn tiền (P05/P10):
    // Nếu hoàn > 500.000đ: Bắt buộc phải có phiếu duyệt Maker-Checker đã APPROVED từ Quản lý
    if (amountVnd > APPROVAL_FREE_REFUND_VND) {
      const approval = await this.makerChecker.findUsableApproval('RETURN_REFUND', record.returnId, amountVnd);
      if (!approval) {
        throw new ForbiddenException(
          `A refund of ${amountVnd.toLocaleString(
            'en-US',
          )} VND (above 500,000 VND) needs Maker-Checker approval from a manager before it is paid`,
        );
      }
    }

    const inspectedStatus = record.status;
    const claimedNow = inspectedStatus !== 'REFUND_PENDING';
    if (claimedNow) {
      await this.persistTransition(
        this.withStatus(record, 'REFUND_PENDING', actor, `Refund of ${amountVnd.toLocaleString('en-US')} VND started.`),
        inspectedStatus,
      );
    }
    const claimed = this.getReturn(returnId);

    // 1. Khóa trần hoàn tiền (I03, SC08)
    try {
      await this.paymentClient.reserveRefundCeiling(record.orderId, amountVnd, record.returnId);
    } catch (error) {
      if (claimedNow && error instanceof ConflictException) {
        await this.persistTransition(
          this.withStatus(claimed, inspectedStatus, actor, 'The refund could not be reserved, so it was not started.'),
          'REFUND_PENDING',
        );
      }
      throw error;
    }

    // 2. Chuyển tiền qua đối tác / simulator
    await this.paymentClient.executeRefundPayout(record.orderId, amountVnd, record.returnId);

    const refunded = this.withStatus(
      claimed,
      'REFUNDED',
      actor,
      `Refund of ${amountVnd.toLocaleString('en-US')} VND paid to the customer (I03/SC08).`,
    );
    refunded.refund = { amountVnd, goodsVnd, shippingVnd, status: 'COMPLETED' };
    const saved = await this.persistTransition(refunded, 'REFUND_PENDING');
    await this.executeRefundApproval(returnId, amountVnd);
    return saved;
  }

  private async executeRefundApproval(returnId: string, amountVnd: number): Promise<void> {
    const approval = await this.makerChecker.findUsableApproval('RETURN_REFUND', returnId, amountVnd);
    if (approval) await this.makerChecker.markExecuted(approval.approvalId);
  }

  private withStatus(
    record: ReturnCaseRecord,
    status: ReturnCaseRecord['status'],
    actor: string,
    note: string,
  ): ReturnCaseRecord {
    const next = structuredClone(record);
    const nowIso = new Date().toISOString();
    next.status = status;
    next.updatedAt = nowIso;
    next.timeline.push({ at: nowIso, actor, note });
    return next;
  }

  /**
   * Tạo yêu cầu phê duyệt Maker-Checker cho hoàn tiền giá trị lớn > 500.000đ (P05/P10)
   */
  async requestRefundApproval(returnId: string, makerUserId: string, reason?: string) {
    await this.reload(returnId);
    const record = this.getReturn(returnId);
    this.assertNotExchanged(record);
    if (!record.decidedAt || ['REFUNDED', 'REJECTED'].includes(record.status)) {
      throw new ConflictException('Only a decided, unpaid return can be sent for approval');
    }
    if (record.refundableAmountVnd <= APPROVAL_FREE_REFUND_VND) {
      throw new ConflictException('This refund does not need an approval');
    }
    return this.makerChecker.createApprovalRequest({
      requestType: 'RETURN_REFUND',
      referenceId: returnId,
      amountVnd: record.refundableAmountVnd,
      makerUserId,
      reason:
        reason ||
        `Approval requested for a refund of ${record.refundableAmountVnd.toLocaleString(
          'en-US',
        )} VND for return ${returnId}`,
    });
  }

  async exchangeReturn(returnId: string, request: ExchangeRequest, actor: string): Promise<ReturnCaseRecord> {
    await this.releaseCancelledExchange(returnId);
    const current = this.getReturn(returnId);
    const claim = `CLAIM-${returnId}`;
    if (current.linkedOrderId && current.linkedOrderId !== claim) this.assertNotExchanged(current);
    if (current.decidedAt || !['QC_PASSED', 'QC_FAILED'].includes(current.status)) {
      throw new ConflictException('Only an inspected return without a refund decision can be exchanged');
    }
    const lines = this.exchangeLines(current, request);
    await this.claimExchange(current, claim);

    const attempt = 1 + this.getReturn(returnId).timeline.filter((entry) =>
      entry.status === 'EXCHANGE_FAILED' || entry.status === 'EXCHANGE_RELEASED').length;
    let orderId: string;
    try {
      ({ orderId } = await this.orderClient.createExchange({
        returnId,
        originalOrderId: current.orderId,
        warehouseId: current.warehouseId,
        attempt,
        items: lines,
      }));
    } catch (error) {
      if (!(error instanceof ExchangeRefused)) throw error;
      await this.clearExchangeClaim(returnId, actor, error.message);
      throw new ConflictException(error.message);
    }
    return this.completeExchange(returnId, orderId, lines, actor);
  }

  private exchangeLines(record: ReturnCaseRecord, request: ExchangeRequest) {
    const eligible = record.items
      .map((item) => ({ item, units: request.sellerFault ? item.receivedQuantity : item.qcPassedQuantity }))
      .filter(({ units }) => units > 0);
    const chosen = new Map(request.lines.map((line) => [line.skuId, line.replacementSkuId?.trim()]));
    if (
      eligible.length === 0 ||
      chosen.size !== request.lines.length ||
      chosen.size !== eligible.length ||
      eligible.some(({ item }) => !chosen.get(item.skuId))
    ) {
      throw new BadRequestException('Name a replacement SKU for every eligible line, once each');
    }
    return eligible.map(({ item, units }) => ({
      skuId: chosen.get(item.skuId)!,
      replacesSkuId: item.skuId,
      quantity: units,
    }));
  }

  private async claimExchange(current: ReturnCaseRecord, claim: string): Promise<void> {
    if (this.dbReady()) {
      const result = await this.db.query(
        `UPDATE support.rma_requests SET linked_order_id = 'CLAIM-' || rma_id, is_exchange = TRUE, updated_at = NOW()
         WHERE rma_id = $1 AND status IN ('QC_PASSED', 'QC_FAILED') AND decided_at IS NULL
           AND (linked_order_id IS NULL OR linked_order_id = 'CLAIM-' || rma_id)`,
        [current.returnId],
      );
      if (result.rowCount !== 1) {
        throw new ConflictException('The return changed before the exchange could start');
      }
    }
    this.returnCases.set(current.returnId, { ...current, isExchange: true, linkedOrderId: claim });
  }

  private async clearExchangeClaim(returnId: string, actor: string, reason: string): Promise<void> {
    const { linkedOrderId: _claim, ...record } = this.getReturn(returnId);
    const entry = { status: 'EXCHANGE_FAILED', at: new Date().toISOString(), actor, note: `Exchange refused: ${reason}` };
    if (this.dbReady()) {
      await this.db.transaction(async (client) => {
        await client.query(
          `UPDATE support.rma_requests SET linked_order_id = NULL, is_exchange = FALSE, updated_at = NOW()
           WHERE rma_id = $1 AND linked_order_id = 'CLAIM-' || rma_id`,
          [returnId],
        );
        await this.writeTimeline(client, returnId, entry);
      });
    }
    this.returnCases.set(returnId, { ...record, isExchange: false, timeline: [...record.timeline, entry] });
  }

  private async completeExchange(
    returnId: string,
    orderId: string,
    lines: Array<{ replacesSkuId: string; quantity: number }>,
    actor: string,
  ): Promise<ReturnCaseRecord> {
    const record = this.getReturn(returnId);
    const at = new Date().toISOString();
    const entry = { status: record.status, at, actor, note: `Linked exchange order ${orderId}.` };
    const accepted = new Map(lines.map((line) => [line.replacesSkuId, line.quantity]));
    const next: ReturnCaseRecord = {
      ...record,
      linkedOrderId: orderId,
      isExchange: true,
      decidedBy: actor,
      decidedAt: at,
      updatedAt: at,
      refundableAmountVnd: 0,
      shippingRefundVnd: 0,
      refund: null,
      items: record.items.map((item) => ({ ...item, acceptedQuantity: accepted.get(item.skuId) ?? 0 })),
      timeline: [...record.timeline, entry],
    };
    if (this.dbReady()) {
      await this.db.transaction(async (client) => {
        const result = await client.query(
          `UPDATE support.rma_requests SET linked_order_id = $2, refundable_amount_vnd = 0, shipping_refund_vnd = 0,
             decided_by = $3, decided_at = NOW(), updated_at = NOW()
           WHERE rma_id = $1 AND linked_order_id = 'CLAIM-' || rma_id`,
          [returnId, orderId, actor],
        );
        if (result.rowCount !== 1) {
          const stored = await client.query('SELECT linked_order_id FROM support.rma_requests WHERE rma_id = $1', [
            returnId,
          ]);
          if (stored.rows[0]?.linked_order_id !== orderId) {
            throw new ConflictException(`The return changed; replacement order ${orderId} could not be linked`);
          }
          return;
        }
        for (const item of next.items) {
          await client.query('UPDATE support.rma_items SET accepted_qty = $3 WHERE rma_id = $1 AND sku_id = $2', [
            returnId,
            item.skuId,
            item.acceptedQuantity,
          ]);
        }
        await this.writeTimeline(client, returnId, entry);
      });
    }
    this.returnCases.set(returnId, next);
    return next;
  }

  async releaseCancelledExchange(returnId: string): Promise<void> {
    await this.reload(returnId);
    const current = this.getReturn(returnId);
    const orderId = current.linkedOrderId;
    if (!orderId || orderId === `CLAIM-${returnId}` || !current.decidedAt) return;
    const order = await this.orderClient.getOrder(orderId);
    if (order?.status !== 'CANCELLED') return;

    const { linkedOrderId: _order, decidedAt: _at, decidedBy: _by, ...record } = current;
    const at = new Date().toISOString();
    const entry = {
      status: 'EXCHANGE_RELEASED',
      at,
      actor: 'system',
      note: `Replacement order ${orderId} was cancelled.`,
    };
    if (this.dbReady()) {
      await this.db.transaction(async (client) => {
        const result = await client.query(
          `UPDATE support.rma_requests SET linked_order_id = NULL, is_exchange = FALSE, decided_by = NULL,
             decided_at = NULL, updated_at = NOW()
           WHERE rma_id = $1 AND linked_order_id = $2`,
          [returnId, orderId],
        );
        if (result.rowCount !== 1) return;
        await client.query('UPDATE support.rma_items SET accepted_qty = 0 WHERE rma_id = $1', [returnId]);
        await this.writeTimeline(client, returnId, entry);
      });
    }
    this.returnCases.set(returnId, {
      ...record,
      isExchange: false,
      updatedAt: at,
      items: record.items.map((item) => ({ ...item, acceptedQuantity: 0 })),
      timeline: [...record.timeline, entry],
    });
  }

  private async writeTimeline(
    client: PoolClient,
    returnId: string,
    entry: { status: string; actor: string; note: string; at: string },
  ): Promise<void> {
    await client.query(
      `INSERT INTO support.rma_timeline (rma_id, status, actor, note, created_at)
       VALUES ($1, $2, $3, $4, $5)`,
      [returnId, entry.status, entry.actor, entry.note, entry.at],
    );
  }

  async openUndeliveredRefund(
    orderId: string,
    shipmentId: string,
    sellerFault: boolean,
    actor: string,
  ): Promise<ReturnCaseRecord> {
    await this.ensureHydrated();
    const returnId = `RET-UND-${shipmentId}`;
    const existing = this.returnCases.get(returnId);
    if (existing && existing.orderId === orderId) return existing;

    const order = await this.orderClient.getOrder(orderId);
    if (!order) throw new NotFoundException(`Order ${orderId} was not found`);
    if (order.status === 'CANCELLED') throw new ConflictException('The order is cancelled and refunded as a whole');
    if (order.paymentMethod === 'COD') {
      throw new ConflictException('Cash on delivery: no money was taken for undelivered units');
    }
    if (order.paymentMethod === EXCHANGE_PAYMENT_METHOD) {
      throw new ConflictException('A replacement order has nothing to refund');
    }
    const parcels = await this.orderClient.listParcels(orderId);
    const parcel = this.undeliveredParcel(parcels, shipmentId);
    const draft = this.undeliveredRecord(returnId, order, parcel, actor);
    const accepted = new Map(draft.items.map((item) => [item.skuId, item.quantity]));
    const decide = (others: ReturnCaseRecord[]) =>
      this.withDecision(draft, others, accepted, { lines: [], sellerFault }, actor);

    if (!this.dbReady()) {
      const created = decide(this.listReturns({ orderId }));
      this.returnCases.set(returnId, created);
      return created;
    }
    const created = await this.db.transaction(async (client) => {
      await lockOrder(client, orderId);
      const others = await this.loadCases({ orderId }, client);
      const stored = others.find((other) => other.returnId === returnId);
      if (stored) return stored;
      const decided = decide(others);
      await this.writeRma(client, decided, decided.timeline[decided.timeline.length - 1]);
      await refreshCeilings(client, orderId);
      return decided;
    });
    this.returnCases.set(returnId, created);
    return created;
  }

  private undeliveredParcel(parcels: ParcelDetail[], shipmentId: string): ParcelDetail {
    const parcel = parcels.find((candidate) => candidate.shipmentId === shipmentId);
    if (!parcel) throw new NotFoundException(`Shipment ${shipmentId} was not found for this order`);
    if (!['RETURNED_TO_WAREHOUSE', 'STOPPED_FOR_CANCEL'].includes(parcel.status)) {
      throw new ConflictException('Only a returned or stopped parcel can be refunded');
    }
    const delivered = parcels.some((candidate) => candidate.items.some((item) => item.deliveredQuantity > 0));
    const onItsWay = parcels.some(
      (candidate) => candidate.shipmentId !== shipmentId && WITH_CARRIER.includes(candidate.status),
    );
    if (!delivered && !onItsWay) {
      throw new ConflictException('Nothing of this order was or will be delivered. Cancel the order instead');
    }
    return parcel;
  }

  private undeliveredRecord(
    returnId: string,
    order: NonNullable<Awaited<ReturnType<OrderClient['getOrder']>>>,
    parcel: ParcelDetail,
    actor: string,
  ): ReturnCaseRecord {
    const items: ReturnCaseLine[] = parcel.items.flatMap((line) => {
      const ordered = order.items.find((item) => item.skuId === line.skuId);
      const units = line.quantity - line.deliveredQuantity;
      if (!ordered || units <= 0) return [];
      const lineNetVnd = ordered.unitPriceVnd * ordered.quantity - ordered.lineDiscountVnd;
      return [{
        skuId: line.skuId,
        skuName: ordered.skuName || line.skuId,
        quantity: units,
        receivedQuantity: units,
        qcPassedQuantity: units,
        qcFailedQuantity: 0,
        acceptedQuantity: units,
        lineQuantity: ordered.quantity,
        lineNetVnd,
        allocatedUnitPaidVnd: Math.floor(lineNetVnd / ordered.quantity),
      }];
    });
    if (items.length === 0) throw new ConflictException('This parcel has no undelivered units');
    const at = new Date().toISOString();
    return {
      returnId,
      orderId: order.orderId,
      customerId: order.customerId,
      warehouseId: parcel.warehouseId,
      status: 'QC_PASSED',
      reason: UNDELIVERED_REASON,
      items,
      refundableAmountVnd: 0,
      shippingRefundVnd: 0,
      refund: null,
      isExchange: false,
      rejectionNote: '',
      sellerFault: false,
      orderUnits: order.items.reduce((total, item) => total + item.quantity, 0),
      orderShippingFeeVnd: order.shippingFeeVnd,
      createdAt: at,
      updatedAt: at,
      timeline: [{ at, actor, note: `Refund of undelivered units of shipment ${parcel.shipmentId}.` }],
    };
  }

  /**
   * Cập nhật bản ghi trả hàng nội bộ
   */
  updateRecord(record: ReturnCaseRecord): void {
    this.returnCases.set(record.returnId, record);
  }
}
