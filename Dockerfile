# Build stage
FROM golang:1.25.13 AS build
WORKDIR /app

# Copy Go dependency files first so Docker can cache module downloads.
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the project.
COPY . .

# Refuse to build an image from stale generated API contracts.
RUN make docs-tools && make docs-check

# Build static application and maintenance binaries.
RUN CGO_ENABLED=0 GOOS=linux go build -o /out/server ./cmd/server && \
    CGO_ENABLED=0 GOOS=linux go build -o /out/dbcleanup ./cmd/dbcleanup

# Deploy stage
FROM alpine:3.20.2
WORKDIR /app

# Install ca-certificates and sqlite for backups/debugging.
# Do not install OS tzdata for named zones. Derived services should blank-import
# time/tzdata so Go embeds the timezone database in the static server binary.
RUN apk add --no-cache ca-certificates sqlite && \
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
