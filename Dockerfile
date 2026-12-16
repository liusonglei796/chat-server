FROM golang:1.26-alpine AS builder

WORKDIR /app

ENV GOPROXY=https://goproxy.cn,direct

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG SERVICE_PATH=./app/connector/cmd/server
RUN CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo -o app ${SERVICE_PATH}

FROM alpine:3.18

ENV GOLANG_PROTOBUF_REGISTRATION_CONFLICT=warn
ENV APP_ENV=prod
WORKDIR /app

RUN mkdir -p /app/static/avatars /app/static/files

COPY --from=builder /app/web /app/web

COPY --from=builder /app/app .

RUN addgroup -S appuser && adduser -S appuser -G appuser && \
    chown -R appuser:appuser /app/static
USER appuser

EXPOSE 8000

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget --no-verbose --tries=1 --spider http://localhost:8000/metrics || exit 1

ENTRYPOINT ["./app"]
