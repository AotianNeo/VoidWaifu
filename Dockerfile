# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY web ./web

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/voidwaifu ./cmd/voidwaifu

FROM alpine:3.21
RUN apk add --no-cache ca-certificates git bash tzdata \
    && adduser -D -h /app voidwaifu

WORKDIR /app
COPY --from=builder /out/voidwaifu /app/voidwaifu
COPY default ./default

RUN chown -R voidwaifu:voidwaifu /app
USER voidwaifu

EXPOSE 8000
ENV VOIDWAIFU_HOST=0.0.0.0 \
    VOIDWAIFU_PORT=8000 \
    VOIDWAIFU_DATA_ROOT=/app/data \
    VOIDWAIFU_NO_IMPORT_PROMPT=1 \
    VOIDWAIFU_NO_BROWSER=1

ENTRYPOINT ["/app/voidwaifu", "serve"]
