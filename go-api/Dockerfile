# Stage 1: Build static Go binary
FROM golang:1.22-alpine AS builder
WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY *.go schema.sql ./
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /api .

# Stage 2: Minimal runtime image
FROM alpine:3.20
RUN apk --no-cache add ca-certificates
WORKDIR /app

COPY --from=builder /api ./api
COPY --from=builder /app/schema.sql ./schema.sql

EXPOSE 8000
CMD ["./api"]