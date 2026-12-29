import { INestApplication } from '@nestjs/common';
import { Test } from '@nestjs/testing';
import * as jwt from 'jsonwebtoken';
import { JwtAuthGuard } from '../../../common/guards/jwt-auth.guard';
import { RolesGuard } from '../../../common/guards/roles.guard';
import { configureHttpFoundation } from '../../../common/http/http-foundation';
import { FaultControlService } from '../../reliability/fault-control.service';
import { ReliabilityController } from '../../reliability/reliability.controller';
import { ReliabilityService } from '../../reliability/reliability.service';
import { MonitorState } from '../monitor-state';
import { MonitoringModule } from '../monitoring.module';
import { MonitoringController } from '../monitoring.controller';

const SECRET = 'monitoring-spec-jwt-access-secret-0123456789';

describe('GET /api/v1/backoffice/reliability/live', () => {
  let app: INestApplication;
  let url: string;
  const previousSecret = process.env.JWT_ACCESS_SECRET;
  const state = new MonitorState([{ id: 'api-gateway', expectedInstances: 1 }], ['postgres'], 0);

  const get = (path: string, role?: string) =>
    fetch(`${url}${path}`, {
      headers: role ? { authorization: `Bearer ${jwt.sign({ userId: 'u1', roles: [role] }, SECRET)}` } : {},
    });

  beforeAll(async () => {
    process.env.JWT_ACCESS_SECRET = SECRET;
    jest.spyOn(console, 'log').mockImplementation(() => undefined);
    const module = await Test.createTestingModule({
      controllers: [MonitoringController, ReliabilityController],
      providers: [
        JwtAuthGuard,
        RolesGuard,
        FaultControlService,
        { provide: MonitorState, useValue: state },
        { provide: ReliabilityService, useValue: { overview: async () => ({ scenarios: [] }) } },
      ],
    }).compile();
    app = module.createNestApplication();
    configureHttpFoundation(app);
    await app.listen(0, '127.0.0.1');
    url = await app.getUrl();
  });

  afterAll(async () => {
    await app.close();
    jest.restoreAllMocks();
    process.env.JWT_ACCESS_SECRET = previousSecret;
  });

  it.each(['OPS_MGR', 'ACCESS_ADMIN'])('returns the snapshot to %s in the standard envelope', async (role) => {
    const res = await get('/api/v1/backoffice/reliability/live', role);

    expect(res.status).toBe(200);
    expect((await res.json()).data).toMatchObject({
      intervalSeconds: 1,
      services: [{ id: 'api-gateway', status: 'UNKNOWN', rps: null }],
      dependencies: [{ id: 'postgres', status: 'UNKNOWN' }],
      series: [],
      incidents: [],
    });
  });

  it('rejects anonymous callers and other roles', async () => {
    expect((await get('/api/v1/backoffice/reliability/live')).status).toBe(401);
    expect((await get('/api/v1/backoffice/reliability/live', 'CUSTOMER')).status).toBe(403);
  });

  it('leaves the existing reliability routes in place', async () => {
    const res = await get('/api/v1/backoffice/reliability', 'OPS_MGR');

    expect((await res.json()).data).toEqual({ scenarios: [] });
  });
});

describe('MonitoringModule', () => {
  it('wires the poller and shuts it down with the application', async () => {
    const module = await Test.createTestingModule({ imports: [MonitoringModule] }).compile();
    const app = module.createNestApplication();

    await app.init();

    expect(app.get(MonitorState).snapshot(Date.now()).services).toHaveLength(9);
    await app.close();
  });
});
