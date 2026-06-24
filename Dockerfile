# --- Build stage ---
FROM golang:1.25-alpine AS builder

WORKDIR /src
COPY go.mod ./
COPY cmd/ cmd/
COPY internal/ internal/

RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /gws ./cmd/bot

# --- Runtime stage ---
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata

WORKDIR /app
COPY --from=builder /gws .
COPY web/ web/

EXPOSE 9999

ENTRYPOINT ["./gws"]
