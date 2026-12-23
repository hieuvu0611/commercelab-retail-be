import { Body, Controller, ForbiddenException, Get, Param, Post, Put, Req, UseGuards } from '@nestjs/common';
import { JwtAuthGuard } from '../../common/guards/jwt-auth.guard';
import { ApiResult } from '../../common/http/api-response.interceptor';
import { Roles } from '../../common/guards/roles.decorator';
import { RolesGuard } from '../../common/guards/roles.guard';
import { ReliabilityService, RunnerHeartbeat, RunReport } from './reliability.service';

@Controller('/api/v1/backoffice/reliability')
@UseGuards(JwtAuthGuard, RolesGuard)
export class ReliabilityController {
  constructor(private readonly reliability: ReliabilityService) {}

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
  async request(@Body() body: { scenarioId?: string }) {
    return new ApiResult(await this.reliability.request(body?.scenarioId ?? ''), 'Run queued');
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

  private requireRunner(req: { user?: { isInternal?: boolean } }): void {
    if (!req.user?.isInternal) {
      throw new ForbiddenException({ code: 'FORBIDDEN', message: 'Only the test runner can do this' });
    }
  }
}
