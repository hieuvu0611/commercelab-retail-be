import {
  Body,
  Controller,
  ForbiddenException,
  Get,
  Headers,
  NotFoundException,
  Param,
  Post,
  Query,
  Req,
  UseGuards,
  BadRequestException,
} from '@nestjs/common';
import { MakerCheckerPolicyService } from './common/guards/maker-checker.guard';
import { returnIdFor } from './modules/returns-rma/return-id';
import { ReturnsRmaService } from './modules/returns-rma/returns.service';
import { ExceptionCasesService, CaseCategory, CaseFollowUp } from './modules/exception-cases/exception-cases.service';
import { FulfillmentCaseClient } from './modules/exception-cases/fulfillment-case.client';
import { AuditLogsService } from './modules/audit-logs/audit-logs.service';
import { ManagementMetricsService } from './modules/metrics/management-metrics.service';
import { ClickhouseAnalyticsService } from './modules/analytics/clickhouse-analytics.service';
import { CreateOrderReturnRequestDto, CreateReturnRequestDto, ExchangeRequestDto, RefundDecisionDto, UndeliveredRefundDto } from './modules/returns-rma/create-return.dto';
import { ExceptionalRefundDto, ExceptionalRefundsService } from './modules/exceptional-refunds/exceptional-refunds.service';
import { ApiResult } from './common/http/api-response.interceptor';
import { DatabaseService } from './database/database.service';
import { AuthenticatedUser, JwtAuthGuard } from './common/guards/jwt-auth.guard';
import { RolesGuard } from './common/guards/roles.guard';
import { Roles } from './common/guards/roles.decorator';
import {
  canAccessWarehouse,
  WAREHOUSE_MUTATION_CROSS_ROLES,
  WarehouseScopeGuard,
} from './common/guards/warehouse.guard';
import { readiness, READINESS_TIMEOUT_MS } from './common/http/readiness';

const BACKOFFICE_STAFF_ROLES = new Set([
  'CSKH',
  'CSKH_LEAD',
  'SUPPORT_AGENT',
  'SUPPORT_STAFF',
  'SUPPORT_LEAD',
  'WAREHOUSE_STAFF',
  'WAREHOUSE_MGR',
  'DELIVERY_COORD',
  'FINANCE',
  'FINANCE_MGR',
  'PROCUREMENT',
  'PROCUREMENT_STAFF',
  'PROCUREMENT_MGR',
  'OPS_MGR',
  'OPS_DIRECTOR',
  'ACCESS_ADMIN',
  'ADMIN',
]);

const APPROVAL_FEED_WINDOW_MS = 7 * 24 * 60 * 60 * 1000;

const WAREHOUSE_CASE_CATEGORIES = new Set<CaseCategory>(['PICK_SHORTFALL', 'DELIVERY_FAILED', 'PARTIAL_DELIVERY']);

@Controller()
export class AppController {
  constructor(
    private readonly makerChecker: MakerCheckerPolicyService,
    private readonly returnsService: ReturnsRmaService,
    private readonly exceptionCases: ExceptionCasesService,
    private readonly databaseService: DatabaseService,
    private readonly auditLogs: AuditLogsService,
    private readonly metricsService: ManagementMetricsService,
    private readonly clickhouseAnalytics: ClickhouseAnalyticsService,
    private readonly fulfillmentCases: FulfillmentCaseClient,
    private readonly exceptionalRefunds: ExceptionalRefundsService,
  ) {}

  @Get('/health')
  health() {
    this.databaseService.refreshConnectionState();
    return new ApiResult(
      {
        service: 'backoffice-support-service',
        runtime: 'NestJS',
        postgresSchema: 'support',
        postgresConnected: this.databaseService.lastKnownConnected(),
      },
      'backoffice-support-service healthy',
    );
  }

  @Get('/ready')
  async ready() {
    const states = await readiness.check(() => this.databaseService.ping(), READINESS_TIMEOUT_MS);
    return new ApiResult(states, 'ready');
  }

  // ==========================================
  // CUSTOMER & GENERAL RETURNS API (/api/v1/returns)
  // ==========================================

  @Post('/api/v1/returns')
  @UseGuards(JwtAuthGuard)
  async createReturn(
    @Req() req: any,
    @Body() body: CreateReturnRequestDto,
    @Headers('idempotency-key') idempotencyKey?: string,
  ) {
    const customerId = req.user?.userId || 'cust-default';
    const authHeader = req.headers?.authorization as string | undefined;
    const rmaId = returnIdFor(req.user, customerId, body.rmaId, idempotencyKey);
    const result = await this.returnsService.openRmaRequest({ ...body, rmaId }, customerId, authHeader);
    return new ApiResult(result, 'Return request created successfully');
  }

  @Get('/api/v1/returns')
  @UseGuards(JwtAuthGuard)
  async listReturns(
    @Req() req: any,
    @Query('orderId') orderId?: string,
    @Query('status') status?: string,
  ) {
    await this.returnsService.ensureHydrated();
    const customerId = req.user?.roles?.includes('ADMIN') ? undefined : req.user?.userId;
    const items = this.returnsService.listReturns({ orderId, status, customerId });
    return new ApiResult(items, 'Returns retrieved successfully', {
      total: items.length,
      page: 1,
      pageCount: 1,
      limit: items.length || 20,
    });
  }

  private isBackofficeStaff(user?: AuthenticatedUser): boolean {
    if (!user) return false;
    if (user.isInternal) return true;
    return (user.roles || []).some((role) => BACKOFFICE_STAFF_ROLES.has(role));
  }

  @Get('/api/v1/returns/:returnId')
  @UseGuards(JwtAuthGuard)
  async getReturnDetail(@Req() req: any, @Param('returnId') returnId: string) {
    await this.returnsService.ensureHydrated();
    const item = this.returnsService.getReturn(returnId);
    const user = req.user as AuthenticatedUser | undefined;
    if (!this.isBackofficeStaff(user) && item.customerId !== user?.userId) {
      throw new ForbiddenException('You do not have permission to view this return request');
    }
    return new ApiResult(item, 'Return detail retrieved successfully');
  }

  @Post('/api/v1/orders/:orderId/returns')
  @UseGuards(JwtAuthGuard)
  async createOrderReturn(
    @Req() req: any,
    @Param('orderId') orderId: string,
    @Body() body: CreateOrderReturnRequestDto,
    @Headers('idempotency-key') idempotencyKey?: string,
  ) {
    const customerId = req.user?.userId || 'cust-default';
    const authHeader = req.headers?.authorization as string | undefined;
    const rmaId = returnIdFor(req.user, customerId, body.rmaId, idempotencyKey);
    const result = await this.returnsService.openRmaRequest({ ...body, orderId, rmaId }, customerId, authHeader);
    return new ApiResult(result, 'Return request created successfully');
  }

  @Get('/api/v1/orders/:orderId/returns')
  @UseGuards(JwtAuthGuard)
  async listOrderReturns(@Req() req: any, @Param('orderId') orderId: string) {
    await this.returnsService.ensureHydrated();
    const user = req.user as AuthenticatedUser | undefined;
    const allForOrder = this.returnsService.listReturns({ orderId });
    if (!this.isBackofficeStaff(user)) {
      if (allForOrder.some((r) => r.customerId !== user?.userId)) {
        throw new ForbiddenException('You do not have permission to view returns for this order');
      }
      return new ApiResult(
        allForOrder.filter((r) => r.customerId === user?.userId),
        'Order returns retrieved successfully',
      );
    }
    return new ApiResult(allForOrder, 'Order returns retrieved successfully');
  }

  // ==========================================
  // BACKOFFICE & STAFF RETURNS API (/api/v1/backoffice/returns)
  // ==========================================

  @Get('/api/v1/backoffice/returns')
  @UseGuards(JwtAuthGuard, RolesGuard, WarehouseScopeGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async listBackofficeReturns(
    @Req() req: any,
    @Query('status') status?: string,
    @Query('orderId') orderId?: string,
    @Query('warehouseId') warehouseId?: string,
  ) {
    await this.returnsService.ensureHydrated();
    const user = req.user as AuthenticatedUser | undefined;
    if (warehouseId && !canAccessWarehouse(user, warehouseId)) {
      throw new ForbiddenException(`Warehouse scope does not grant access to ${warehouseId}`);
    }
    const items = this.returnsService
      .listReturns({ status, orderId, warehouseId })
      .filter((r) => canAccessWarehouse(user, r.warehouseId));
    return new ApiResult(items, 'Backoffice returns retrieved successfully', {
      total: items.length,
      page: 1,
      pageCount: 1,
      limit: 20,
    });
  }

  @Get('/api/v1/backoffice/returns/:rmaId')
  @UseGuards(JwtAuthGuard, RolesGuard, WarehouseScopeGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async getBackofficeReturnDetail(@Req() req: any, @Param('rmaId') rmaId: string) {
    await this.returnsService.ensureHydrated();
    const user = req.user as AuthenticatedUser | undefined;
    const { warehouseId } = this.returnsService.getReturn(rmaId);
    if (!canAccessWarehouse(user, warehouseId)) {
      throw new ForbiddenException(`Warehouse scope does not grant access to ${warehouseId}`);
    }
    await this.returnsService.releaseCancelledExchange(rmaId);
    const item = this.returnsService.getReturn(rmaId);
    return new ApiResult(item, 'Backoffice return detail retrieved successfully');
  }

  @Post('/api/v1/backoffice/returns/:rmaId/approve')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'OPS_MGR', 'ADMIN')
  async approveBackofficeReturn(@Req() req: any, @Param('rmaId') rmaId: string) {
    await this.returnsService.ensureHydrated();
    const actor = req.user?.userId || 'support-agent';
    const item = await this.returnsService.approveReturn(rmaId, actor);
    return new ApiResult(item, 'Return request approved successfully');
  }

  @Post('/api/v1/backoffice/returns/:rmaId/receive')
  @UseGuards(JwtAuthGuard, RolesGuard, WarehouseScopeGuard)
  @Roles('WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'OPS_MGR', 'ADMIN')
  async receiveReturnParcel(@Req() req: any, @Param('rmaId') rmaId: string) {
    await this.returnsService.ensureHydrated();
    const existing = this.returnsService.getReturn(rmaId);
    if (!canAccessWarehouse(req.user, existing.warehouseId, WAREHOUSE_MUTATION_CROSS_ROLES)) {
      throw new ForbiddenException(`Warehouse scope does not grant access to ${existing.warehouseId}`);
    }
    const actor = req.user?.userId || 'warehouse-staff';
    const item = await this.returnsService.receiveRma(rmaId, actor);
    return new ApiResult(item, 'Return parcel received by warehouse (SC07)');
  }

  @Post('/api/v1/backoffice/returns/:rmaId/qc')
  @UseGuards(JwtAuthGuard, RolesGuard, WarehouseScopeGuard)
  @Roles('WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'OPS_MGR', 'ADMIN')
  async submitQcInspection(
    @Req() req: any,
    @Param('rmaId') rmaId: string,
    @Body('results') results: Array<{ skuId: string; passedQuantity: number; failedQuantity: number }>,
  ) {
    await this.returnsService.ensureHydrated();
    const existing = this.returnsService.getReturn(rmaId);
    if (!canAccessWarehouse(req.user, existing.warehouseId, WAREHOUSE_MUTATION_CROSS_ROLES)) {
      throw new ForbiddenException(`Warehouse scope does not grant access to ${existing.warehouseId}`);
    }
    const actor = req.user?.userId || 'qc-inspector';
    const item = await this.returnsService.submitQcResult(rmaId, results || [], actor);
    return new ApiResult(item, 'QC inspection recorded successfully (SC07)');
  }

  @Post('/api/v1/backoffice/returns/:rmaId/decision')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'OPS_MGR', 'ADMIN')
  async decideReturnRefund(@Req() req: { user?: AuthenticatedUser }, @Param('rmaId') rmaId: string, @Body() body: RefundDecisionDto) {
    await this.returnsService.ensureHydrated();
    const actor = req.user?.userId || 'support-agent';
    const item = await this.returnsService.decideRefund(rmaId, body, actor);
    return new ApiResult(item, 'Refund decision saved');
  }

  @Post('/api/v1/backoffice/returns/:rmaId/refund')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async disburseReturnRefund(@Req() req: any, @Param('rmaId') rmaId: string) {
    await this.returnsService.ensureHydrated();
    const actor = req.user?.userId || 'finance-officer';
    const item = await this.returnsService.disburseRefund(rmaId, actor);
    return new ApiResult(item, 'Refund disbursed successfully through payment simulator (I03/SC08)');
  }

  @Post('/api/v1/backoffice/returns/:rmaId/request-approval')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'OPS_MGR', 'ADMIN')
  async requestRefundApproval(
    @Req() req: any,
    @Param('rmaId') rmaId: string,
    @Body('reason') reason?: string,
  ) {
    const makerUserId = req.user?.userId || 'support-agent';
    const record = await this.returnsService.requestRefundApproval(rmaId, makerUserId, reason);
    return new ApiResult(record, 'Refund approval request created successfully');
  }

  @Get('/api/v1/backoffice/approval-feed')
  @UseGuards(JwtAuthGuard)
  async approvalFeed(@Req() req: { user?: AuthenticatedUser }) {
    if (!req.user?.isInternal) {
      throw new ForbiddenException('Only internal services may read the approval feed');
    }
    const since = Date.now() - APPROVAL_FEED_WINDOW_MS;
    const items = (await this.makerChecker.listApprovals())
      .filter((item) => item.decisionNote !== 'superseded' && Date.parse(item.updatedAt) >= since)
      .map(({ approvalId, requestType, amountVnd, status, makerUserId, createdAt, updatedAt }) => ({
        approvalId, requestType, amountVnd, status, makerUserId, createdAt, changedAt: updatedAt,
      }));
    return new ApiResult(items, 'Approval feed retrieved successfully');
  }

  @Get('/api/v1/backoffice/approvals')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE', 'FINANCE_MGR', 'PROCUREMENT', 'PROCUREMENT_MGR', 'OPS_MGR', 'ACCESS_ADMIN', 'ADMIN')
  async listApprovals(
    @Query('status') status?: string,
    @Query('requestType') requestType?: any,
    @Query('makerUserId') makerUserId?: string,
  ) {
    const list = await this.makerChecker.listApprovals({ status, requestType, makerUserId });
    const linked = await this.exceptionalRefunds.withOrderIds(list);
    return new ApiResult(linked, 'Approvals retrieved successfully');
  }

  @Get('/api/v1/backoffice/approvals/:id')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE', 'FINANCE_MGR', 'PROCUREMENT', 'PROCUREMENT_MGR', 'OPS_MGR', 'ACCESS_ADMIN', 'ADMIN')
  async getApprovalDetail(@Param('id') id: string) {
    const item = await this.makerChecker.getApproval(id);
    if (!item) {
      throw new NotFoundException(`Approval request ${id} not found`);
    }
    return new ApiResult(item, 'Approval detail retrieved successfully');
  }

  @Post('/api/v1/backoffice/approvals/:id/decide')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE_MGR', 'PROCUREMENT_MGR', 'OPS_MGR', 'ADMIN')
  async decideApproval(
    @Req() req: any,
    @Param('id') id: string,
    @Body('action') action: 'APPROVE' | 'REJECT',
    @Body('note') note?: string,
  ) {
    const checkerUserId = req.user?.userId || '';
    const checkerRoles: string[] = Array.isArray(req.user?.roles) ? req.user.roles : [];
    const result = await this.makerChecker.decideApproval(
      id,
      checkerUserId,
      checkerRoles,
      action,
      note,
    );
    return new ApiResult(result, `Approval ${action.toLowerCase()}d successfully`);
  }

  @Post('/api/v1/backoffice/returns/:rmaId/reject')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'OPS_MGR', 'ADMIN')
  async rejectBackofficeReturn(
    @Req() req: any,
    @Param('rmaId') rmaId: string,
    @Body('note') note: string,
  ) {
    await this.returnsService.ensureHydrated();
    const actor = req.user?.userId || 'support-agent';
    const item = await this.returnsService.rejectReturn(rmaId, note || 'Ineligible return request', actor);
    return new ApiResult(item, 'Return request rejected and ceiling released');
  }

  @Post('/api/v1/backoffice/returns/:rmaId/exchange')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'OPS_MGR', 'ADMIN')
  async createExchangeOrder(
    @Req() req: { user?: AuthenticatedUser },
    @Param('rmaId') rmaId: string,
    @Body() body: ExchangeRequestDto,
  ) {
    await this.returnsService.ensureHydrated();
    const actor = req.user?.userId || 'support-agent';
    const item = await this.returnsService.exchangeReturn(rmaId, body, actor);
    return new ApiResult(item, 'Replacement order created');
  }

  @Post('/api/v1/backoffice/orders/:orderId/undelivered-refunds')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'OPS_MGR', 'ADMIN')
  async createUndeliveredRefund(
    @Req() req: { user?: AuthenticatedUser },
    @Param('orderId') orderId: string,
    @Body() body: UndeliveredRefundDto,
  ) {
    const actor = req.user?.userId || 'support-agent';
    const item = await this.returnsService.openUndeliveredRefund(orderId, body.shipmentId, body.sellerFault, actor);
    return new ApiResult(item, 'Undelivered units are ready to be refunded');
  }

  @Post('/api/v1/backoffice/orders/:orderId/exceptional-refunds')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_LEAD', 'OPS_MGR', 'ADMIN')
  async requestExceptionalRefund(
    @Req() req: { user?: AuthenticatedUser },
    @Param('orderId') orderId: string,
    @Body() body: ExceptionalRefundDto,
  ) {
    const actor = req.user?.userId || 'support-agent';
    const item = await this.exceptionalRefunds.request(orderId, body.amountVnd, body.reason, actor);
    return new ApiResult(item, 'Exceptional refund sent for approval');
  }

  @Get('/api/v1/backoffice/orders/:orderId/exceptional-refunds')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_LEAD', 'OPS_MGR', 'FINANCE', 'FINANCE_MGR', 'ADMIN')
  async listExceptionalRefunds(@Param('orderId') orderId: string) {
    const items = await this.exceptionalRefunds.list(orderId);
    return new ApiResult(items, 'Exceptional refunds retrieved successfully');
  }

  @Post('/api/v1/backoffice/exceptional-refunds/:refundId/pay')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('FINANCE', 'FINANCE_MGR', 'ADMIN')
  async payExceptionalRefund(@Req() req: { user?: AuthenticatedUser }, @Param('refundId') refundId: string) {
    const actor = req.user?.userId || 'finance-officer';
    const item = await this.exceptionalRefunds.pay(refundId, actor);
    return new ApiResult(item, 'Exceptional refund paid');
  }

  // ==========================================
  // EXCEPTION CASES & APPROVALS
  // ==========================================

  @Post('/api/v1/backoffice/exception-cases')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'DELIVERY_COORD', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async createExceptionCase(
    @Req() req: any,
    @Body() body: {
      referenceId: string;
      category: any;
      summary: string;
      evidenceUrl?: string;
      caseId?: string;
    } & CaseFollowUp,
  ) {
    if (!req.user?.isInternal && !body.unknowns?.trim()) {
      throw new BadRequestException({
        code: 'CASE_UNKNOWNS_REQUIRED',
        message: 'unknowns is required when staff open a case',
      });
    }
    const actor = req.user?.userId || 'system-staff';
    const item = await this.exceptionCases.createCase({
      ...body,
      caseId: req.user?.isInternal ? body.caseId : undefined,
      actor,
    });
    return new ApiResult(item, 'Exception case created successfully');
  }

  @Get('/api/v1/backoffice/exception-cases')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'DELIVERY_COORD', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ACCESS_ADMIN', 'ADMIN')
  async listExceptionCases(
    @Query('status') status?: string,
    @Query('category') category?: string,
    @Query('ownerId') ownerId?: string,
    @Query('overdueOnly') overdueOnly?: string,
  ) {
    const items = await this.exceptionCases.listCases({
      status,
      category,
      ownerId,
      overdueOnly: overdueOnly === 'true',
    });
    return new ApiResult(items, 'Exception cases retrieved successfully', {
      total: items.length,
      page: 1,
      pageCount: 1,
      limit: items.length || 20,
    });
  }

  @Get('/api/v1/backoffice/exception-cases/:caseId')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'DELIVERY_COORD', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ACCESS_ADMIN', 'ADMIN')
  async getExceptionCaseDetail(@Param('caseId') caseId: string) {
    const item = await this.exceptionCases.getCase(caseId);
    return new ApiResult(item, 'Exception case retrieved successfully');
  }

  @Post('/api/v1/backoffice/exception-cases/:caseId/assign')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async assignExceptionCase(
    @Req() req: any,
    @Param('caseId') caseId: string,
    @Body('ownerId') ownerId: string,
    @Body('nextAction') nextAction?: string,
    @Body('nextActionDueAt') nextActionDueAt?: string,
  ) {
    const actor = req.user?.userId || 'ops-lead';
    const item = await this.exceptionCases.assignCase(caseId, ownerId, actor, { nextAction, nextActionDueAt });
    return new ApiResult(item, `Exception case assigned to ${ownerId} successfully`);
  }

  @Post('/api/v1/backoffice/exception-cases/:caseId/timeline')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('CSKH', 'SUPPORT_AGENT', 'SUPPORT_STAFF', 'SUPPORT_LEAD', 'WAREHOUSE_STAFF', 'WAREHOUSE_MGR', 'DELIVERY_COORD', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async appendCaseTimeline(
    @Req() req: any,
    @Param('caseId') caseId: string,
    @Body() body: { action: string; evidenceUrl?: string; note?: string } & CaseFollowUp,
  ) {
    const actor = req.user?.userId || 'staff';
    const item = await this.exceptionCases.appendTimeline(caseId, {
      ...body,
      actor,
    });
    return new ApiResult(item, 'Timeline entry added to exception case');
  }

  @Post('/api/v1/backoffice/exception-cases/:caseId/resolve')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async resolveExceptionCase(
    @Req() req: any,
    @Param('caseId') caseId: string,
    @Body('evidence') evidence: string,
    @Body('note') note?: string,
  ) {
    const actor = req.user?.userId || 'ops-lead';
    const found = await this.exceptionCases.ensureResolvable(caseId, evidence, note);
    if (found.status !== 'RESOLVED_WITH_EVIDENCE' && WAREHOUSE_CASE_CATEGORIES.has(found.category)) {
      await this.fulfillmentCases.close(caseId);
    }
    const item = await this.exceptionCases.resolveCase(caseId, actor, evidence, note);
    return new ApiResult(item, 'Exception case resolved with evidence successfully');
  }

  // ==========================================
  // AUDIT LOGS QUERY API (P11-T04)
  // ==========================================

  @Get('/api/v1/backoffice/audit-logs')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE_MGR', 'OPS_MGR', 'ACCESS_ADMIN', 'ADMIN')
  async listAuditLogs(
    @Headers('authorization') authorization?: string,
    @Query('source') source?: string,
    @Query('actorId') actorId?: string,
    @Query('event') event?: string,
    @Query('from') from?: string,
    @Query('to') to?: string,
    @Query('page') page?: string,
    @Query('limit') limit?: string,
  ) {
    const { items, ...metadata } = await this.auditLogs.listAuditLogs(
      { source, actorId, event, from, to, page, limit },
      authorization,
    );
    return new ApiResult(items, 'Audit logs retrieved successfully', metadata);
  }

  // ==========================================
  // MANAGEMENT METRICS API (P11-T05, SC12)
  // ==========================================

  @Get('/api/v1/backoffice/metrics')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ACCESS_ADMIN', 'PRODUCT_STAFF', 'MARKETING', 'PROCUREMENT', 'DELIVERY_COORD', 'WAREHOUSE_STAFF', 'ADMIN')
  async getManagementMetrics(@Query('period') period?: string) {
    const data = await this.metricsService.getMetrics(period || 'TODAY');
    return new ApiResult(data, 'Management metrics retrieved successfully');
  }

  // ==========================================
  // CLICKHOUSE OLAP ANALYTICS API (Module 4, SC12)
  // ==========================================

  @Get('/api/v1/backoffice/analytics/olap')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'MARKETING', 'ADMIN')
  async getOlapAnalytics(@Query('period') period?: string) {
    const data = await this.clickhouseAnalytics.getOlapDashboard(period || '30D');
    return new ApiResult(data, 'ClickHouse OLAP analytics retrieved successfully');
  }

  @Post('/api/v1/backoffice/analytics/sync')
  @UseGuards(JwtAuthGuard, RolesGuard)
  @Roles('SUPPORT_LEAD', 'WAREHOUSE_MGR', 'FINANCE', 'FINANCE_MGR', 'OPS_MGR', 'ADMIN')
  async syncOlapAnalytics(@Req() req: any) {
    const authHeader = req.headers?.authorization;
    const data = await this.clickhouseAnalytics.syncFromSources(authHeader);
    return new ApiResult(data, 'ClickHouse OLAP snapshot synchronized successfully');
  }
}
