import { Body, Controller, ForbiddenException, Get, Param, Put, Req, UseGuards } from '@nestjs/common';
import { JwtAuthGuard } from '../../common/guards/jwt-auth.guard';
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
    return { message: 'Reliability scenarios retrieved', data: await this.reliability.overview() };
  }

  @Put('/runs/:runId')
  async record(@Req() req: { user?: { isInternal?: boolean } }, @Param('runId') runId: string, @Body() report: RunReport) {
    if (!req.user?.isInternal) {
      throw new ForbiddenException({ code: 'FORBIDDEN', message: 'Only the test runner can report results' });
    }
    await this.reliability.record(runId, report);
    return { message: 'Run recorded', data: { runId } };
  }
}
