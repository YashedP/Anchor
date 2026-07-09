# Build stage
FROM golang:1.25.12 AS build
WORKDIR /app

# Copy Go dependency files first so Docker can cache module downloads.
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the project.
COPY . .

# Build the application as a static binary.
RUN CGO_ENABLED=0 GOOS=linux go build -o main ./cmd/server/main.go

# Deploy stage
FROM alpine:3.20.2
WORKDIR /app

# Install ca-certificates and sqlite for backups/debugging
RUN apk add --no-cache ca-certificates sqlite

# Set environment variable for runtime
ENV APP_ENV=production

# Copy the binary and runtime assets.
COPY --from=build /app/main .
COPY --from=build /app/content ./content
COPY --from=build /app/docs/api_swagger.json /app/docs/session_swagger.json ./docs/

# Expose the port
EXPOSE 8090

# Command to run
CMD ["./main"]
