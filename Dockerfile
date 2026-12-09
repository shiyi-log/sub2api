FROM node:24-alpine AS dashboard
WORKDIR /src
COPY dashboard/ ./
RUN corepack enable && pnpm install --frozen-lockfile && pnpm typecheck && pnpm build

FROM golang:1.27.4-alpine AS server
WORKDIR /src
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
RUN CGO_ENABLED=0 go build -trimpath -o /manager ./cmd/manager

FROM alpine:3.25
RUN apk add --no-cache ca-certificates && addgroup -S manager && adduser -S -G manager manager
COPY --from=server /manager /usr/local/bin/manager
COPY --from=dashboard /src/dist/ /app/dashboard/
USER manager
ENV MANAGER_LISTEN=0.0.0.0:8098 MANAGER_WEB_DIR=/app/dashboard
EXPOSE 8098
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO /dev/null http://127.0.0.1:8098/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/manager"]
