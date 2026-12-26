# Multi-stage Dockerfile cho NestJS Backoffice Support Service (tối ưu <= 250MB RAM & <= 0.25 CPU)
FROM node:24-alpine AS builder
RUN corepack enable && corepack prepare pnpm@10.13.1 --activate
WORKDIR /app

COPY package.json pnpm-lock.yaml tsconfig.json ./
RUN pnpm install --frozen-lockfile --ignore-scripts

COPY src ./src
RUN pnpm run build && pnpm prune --prod --ignore-scripts

FROM node:24-alpine
WORKDIR /app

ENV NODE_ENV=production
# Khóa V8 Old Space <= 180MB và libuv threadpool = 2 để tổng RSS không vượt ngưỡng 250MB RAM / 0.25 CPU
ENV NODE_OPTIONS="--max-old-space-size=180"
ENV UV_THREADPOOL_SIZE=2
ARG VERSION=unknown
ENV SERVICE_NAME=backoffice-support-service
ENV APP_VERSION=${VERSION}

COPY --from=builder /app/package.json ./package.json
COPY --from=builder /app/node_modules ./node_modules
COPY --from=builder /app/dist ./dist

EXPOSE 8088
CMD ["node", "--max-old-space-size=180", "dist/main.js"]
