# Build stage
FROM golang:1.25.12 AS build
WORKDIR /app

# Copy Go dependency files first so Docker can cache module downloads.
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the project.
COPY . .

# Build the static Anchor server and maintenance command.
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/server ./cmd/server && \
    CGO_ENABLED=0 GOOS=linux go build -o /out/dbcleanup ./cmd/dbcleanup

# Deploy stage
FROM alpine:3.20.2
WORKDIR /app

# Install runtime certificates, IANA timezone data, and sqlite for backups/debugging.
RUN apk add --no-cache ca-certificates sqlite tzdata && \
    adduser -D -u 10001 app

# Use the standard internal HTTP port for Compose deployments.
ENV APP_ENV=production \
    PORT=80

# Copy binaries and runtime assets.
COPY --from=build /out/server ./server
COPY --from=build /out/dbcleanup ./dbcleanup
COPY --from=build /app/content ./content
COPY --from=build /app/docs/api_swagger.json /app/docs/session_swagger.json ./docs/

RUN mkdir -p /app/data && chown -R app:app /app
USER app

EXPOSE 80

ENTRYPOINT ["./server"]
