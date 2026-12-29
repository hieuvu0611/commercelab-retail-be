import { Body, Controller, ForbiddenException, Get, Param, Post, Put, Query, Req, UseGuards } from '@nestjs/common';
import { JwtAuthGuard } from '../../common/guards/jwt-auth.guard';
import { ApiResult } from '../../common/http/api-response.interceptor';
import { Roles } from '../../common/guards/roles.decorator';
import { RolesGuard } from '../../common/guards/roles.guard';
import { FaultCommand, FaultControlService } from './fault-control.service';
import { ReliabilityService, RunnerHeartbeat, RunReport } from './reliability.service';

@Controller('/api/v1/backoffice/reliability')
@UseGuards(JwtAuthGuard, RolesGuard)
export class ReliabilityController {
  constructor(
    private readonly reliability: ReliabilityService,
    private readonly faults: FaultControlService,
  ) {}

  @Get()
  @Roles('OPS_MGR', 'ACCESS_ADMIN')
  async overview() {
    return new ApiResult(await this.reliability.overview(), 'Reliability scenarios retrieved');
  }

  @Get('/runner')
  @Roles('OPS_MGR', 'ACCESS_ADMIN')
  async runner() {
    return new ApiResult(await this.reliability.runner(), 'Runner state retrieved');
  }

  @Post('/runs')
  @Roles('OPS_MGR', 'ACCESS_ADMIN')
  async request(@Body() body: { scenarioId?: string; params?: unknown }) {
    return new ApiResult(await this.reliability.request(body?.scenarioId ?? '', body?.params), 'Run queued');
  }

  @Post('/claim')
  async claim(@Req() req: { user?: { isInternal?: boolean } }, @Body() heartbeat: RunnerHeartbeat) {
    this.requireRunner(req);
    return new ApiResult({ run: await this.reliability.claim(heartbeat) }, 'Runner checked in');
  }

  @Put('/runs/:runId')
  async record(@Req() req: { user?: { isInternal?: boolean } }, @Param('runId') runId: string, @Body() report: RunReport) {
    this.requireRunner(req);
    await this.reliability.record(runId, report);
    return new ApiResult({ runId }, 'Run recorded');
  }

  @Get('/faults')
  async faultState(@Req() req: { user?: { isInternal?: boolean } }, @Query('service') service: string) {
    this.requireFaultAccess(req);
    return new ApiResult({ instances: await this.faults.instances(service) }, 'Instances read');
  }

  @Post('/faults')
  async injectFault(@Req() req: { user?: { isInternal?: boolean } }, @Body() command: FaultCommand) {
    this.requireFaultAccess(req);
    return new ApiResult(await this.faults.apply(command), 'Fault applied');
  }

  private requireFaultAccess(req: { user?: { isInternal?: boolean } }): void {
    this.requireRunner(req);
    if (!this.reliability.runsEnabled()) {
      throw new ForbiddenException({ code: 'RUNS_DISABLED', message: 'Fault control is disabled' });
    }
  }

  private requireRunner(req: { user?: { isInternal?: boolean } }): void {
    if (!req.user?.isInternal) {
      throw new ForbiddenException({ code: 'FORBIDDEN', message: 'Only the test runner can do this' });
    }
  }
}
