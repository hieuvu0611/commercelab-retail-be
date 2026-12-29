import { Module } from '@nestjs/common';
import { AppController } from './app.controller';
import { MakerCheckerPolicyService } from './common/guards/maker-checker.guard';
import { JwtAuthGuard } from './common/guards/jwt-auth.guard';
import { RolesGuard } from './common/guards/roles.guard';
import { WarehouseScopeGuard } from './common/guards/warehouse.guard';
import { ReturnsRmaService } from './modules/returns-rma/returns.service';
import { ExceptionCasesService } from './modules/exception-cases/exception-cases.service';
import { FulfillmentCaseClient } from './modules/exception-cases/fulfillment-case.client';
import { StuckRefundSweeper } from './modules/exception-cases/stuck-refund.sweeper';
import { LedgerCaseClient } from './modules/exception-cases/ledger-case.client';
import { LedgerCaseSweeper } from './modules/exception-cases/ledger-case.sweeper';
import { DatabaseModule } from './database/database.module';
import { PaymentClient } from './modules/returns-rma/payment.client';
import { OrderClient } from './modules/returns-rma/order.client';
import { AuditLogsService } from './modules/audit-logs/audit-logs.service';
import { ManagementMetricsService } from './modules/metrics/management-metrics.service';
import { ClickhouseAnalyticsService } from './modules/analytics/clickhouse-analytics.service';
import { ObservabilityController } from './modules/observability/observability.controller';
import { ObservabilityService } from './modules/observability/observability.service';
import { ReliabilityController } from './modules/reliability/reliability.controller';
import { ReliabilityService } from './modules/reliability/reliability.service';
import { FaultControlService } from './modules/reliability/fault-control.service';
import { MonitoringModule } from './modules/monitoring/monitoring.module';
import { ExceptionalRefundsService } from './modules/exceptional-refunds/exceptional-refunds.service';

@Module({
  imports: [DatabaseModule, MonitoringModule],
  controllers: [AppController, ObservabilityController, ReliabilityController],
  providers: [
    MakerCheckerPolicyService,
    JwtAuthGuard,
    RolesGuard,
    WarehouseScopeGuard,
    ReturnsRmaService,
    ExceptionCasesService,
    FulfillmentCaseClient,
    StuckRefundSweeper,
    LedgerCaseClient,
    LedgerCaseSweeper,
    PaymentClient,
    OrderClient,
    ExceptionalRefundsService,
    AuditLogsService,
    ManagementMetricsService,
    ClickhouseAnalyticsService,
    ObservabilityService,
    ReliabilityService,
    FaultControlService,
  ],
})
export class AppModule {}
