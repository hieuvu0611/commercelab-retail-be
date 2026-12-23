import { Controller, Get, UseGuards } from '@nestjs/common';
import { JwtAuthGuard } from '../../common/guards/jwt-auth.guard';
import { Roles } from '../../common/guards/roles.decorator';
import { RolesGuard } from '../../common/guards/roles.guard';
import { ApiResult } from '../../common/http/api-response.interceptor';
import { MonitorState } from './monitor-state';

@Controller('/api/v1/backoffice/reliability')
@UseGuards(JwtAuthGuard, RolesGuard)
export class MonitoringController {
  constructor(private readonly state: MonitorState) {}

  @Get('/live')
  @Roles('OPS_MGR', 'ACCESS_ADMIN')
  live() {
    return new ApiResult(this.state.snapshot(Date.now()), 'Live snapshot retrieved');
  }
}
