import { Module } from '@nestjs/common';
import { JwtAuthGuard } from '../../common/guards/jwt-auth.guard';
import { RolesGuard } from '../../common/guards/roles.guard';
import { MONITOR_CONFIG, MonitorConfig, readMonitorConfig } from './monitor-config';
import { MonitorState } from './monitor-state';
import { MonitorPoller } from './monitor.poller';
import { MonitoringController } from './monitoring.controller';

@Module({
  controllers: [MonitoringController],
  providers: [
    JwtAuthGuard,
    RolesGuard,
    { provide: MONITOR_CONFIG, useFactory: () => readMonitorConfig(process.env) },
    {
      provide: MonitorState,
      inject: [MONITOR_CONFIG],
      useFactory: ({ services, dependencies }: MonitorConfig) =>
        new MonitorState(
          services.map(({ id }) => id),
          dependencies.map(({ id }) => id),
          Date.now(),
        ),
    },
    MonitorPoller,
  ],
})
export class MonitoringModule {}
