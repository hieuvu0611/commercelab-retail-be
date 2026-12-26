# syntax=docker/dockerfile:1
# Multi-stage Dockerfile cho 9 Go Microservices (tối ưu cho giới hạn <= 250MB RAM & <= 0.25 CPU)
FROM golang:1.26-alpine AS builder

ARG SERVICE_NAME
WORKDIR /src

COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY pkg ./pkg
COPY contracts ./contracts
COPY services/${SERVICE_NAME} ./services/${SERVICE_NAME}

# Strip DWARF/symbol table (-s -w) để giảm kích thước binary (~6MB) và giảm RSS RAM khởi điểm (~8-12MB)
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/service ./services/${SERVICE_NAME}/cmd

FROM alpine:3.24
RUN apk --no-cache add ca-certificates tzdata
WORKDIR /app

COPY --from=builder /out/service /app/service

# Khóa cứng runtime Go cho cấu hình <= 0.25 CPU và <= 250MB RAM
ENV GOMAXPROCS=1
ENV GOMEMLIMIT=220MiB

ARG SERVICE_NAME
ARG VERSION=unknown
ENV SERVICE_NAME=${SERVICE_NAME}
ENV APP_VERSION=${VERSION}

ENTRYPOINT ["/app/service"]
