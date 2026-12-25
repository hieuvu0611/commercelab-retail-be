import { INestApplication } from '@nestjs/common';
import { NestFactory } from '@nestjs/core';
import { AppModule } from './app.module';
import { corsOptions } from './common/http/cors';
import { configureHttpFoundation } from './common/http/http-foundation';
import { validateAuthSecrets } from './common/guards/jwt-auth.guard';
import { readiness } from './common/http/readiness';

function drainOnTerminate(app: INestApplication): void {
  const drainMs = Number(process.env.SHUTDOWN_DRAIN_SECONDS || 0) * 1000;
  for (const signal of ['SIGTERM', 'SIGINT'] as const) {
    process.once(signal, () => {
      readiness.drain();
      setTimeout(() => {
        void app.close().then(() => process.exit(0));
      }, drainMs);
    });
  }
}

async function bootstrap() {
  validateAuthSecrets();
  const app = await NestFactory.create(AppModule);
  configureHttpFoundation(app);
  app.enableCors(corsOptions(process.env));
  drainOnTerminate(app);
  const port = process.env.BACKOFFICE_SUPPORT_PORT || 8088;
  await app.listen(port);
  console.log(`[backoffice-support-service] NestJS listening on :${port} (schema: support, mongo: support_exception_cases)`);
}

bootstrap();
