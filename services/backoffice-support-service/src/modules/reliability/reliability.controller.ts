import { Body, Controller, ForbiddenException, Get, Param, Put, Req, UseGuards } from '@nestjs/common';
import { JwtAuthGuard } from '../../common/guards/jwt-auth.guard';
import { ApiResult } from '../../common/http/api-response.interceptor';
import { Roles } from '../../common/guards/roles.decorator';
import { RolesGuard } from '../../common/guards/roles.guard';
import { ReliabilityService, RunReport } from './reliability.service';

@Controller('/api/v1/backoffice/reliability')
@UseGuards(JwtAuthGuard, RolesGuard)
export class ReliabilityController {
  constructor(private readonly reliability: ReliabilityService) {}

  @Get()
  @Roles('OPS_MGR', 'ACCESS_ADMIN')
  async overview() {
    return new ApiResult(await this.reliability.overview(), 'Reliability scenarios retrieved');
  }

  @Put('/runs/:runId')
  async record(@Req() req: { user?: { isInternal?: boolean } }, @Param('runId') runId: string, @Body() report: RunReport) {
    if (!req.user?.isInternal) {
      throw new ForbiddenException({ code: 'FORBIDDEN', message: 'Only the test runner can report results' });
    }
    await this.reliability.record(runId, report);
    return new ApiResult({ runId }, 'Run recorded');
  }
}
