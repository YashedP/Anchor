# Build stage
FROM golang:1.27.5 AS build
WORKDIR /app

# Copy Go dependency files first so Docker can cache module downloads.
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the project.
COPY . .

# .dockerignore lets in only the files of .git that name the commit, and Go's own
# stamping fails on such a .git. Off here for every build line, also one an app adds.
ENV GOFLAGS=-buildvcs=false

# The version names this build on the start line and on traces. It is APP_VERSION
# if given, else the commit in .git. One with a character outside the set below
# is recorded as "unknown": the linker would split it or refuse it.
ARG APP_VERSION=""

# Build static application and maintenance binaries. The linker ignores a wrong
# path without a word, so the path starts with this module's own name.
RUN set -e; \
    version="$APP_VERSION"; \
    if [ -z "$version" ] && [ -f .git/HEAD ]; then \
        head="$(cat .git/HEAD)"; ref="${head#ref: }"; \
        if [ "$ref" = "$head" ]; then version="$head"; \
        elif [ -f ".git/$ref" ]; then version="$(cat ".git/$ref")"; \
        elif [ -f .git/packed-refs ]; then version="$(awk -v ref="$ref" '$2 == ref { print $1 }' .git/packed-refs)"; \
        fi; \
    fi; \
    case "$version" in \
        *[!A-Za-z0-9._+:/@~-]*) echo "APP_VERSION has an unsafe character; using \"unknown\"" >&2; version=unknown ;; \
    esac; \
    module="$(go list -m)"; \
    flags="-X $module/internal/telemetry.buildVersion=$version"; \
    export CGO_ENABLED=0 GOOS=linux; \
    go build -ldflags "$flags" -o /out/server ./cmd/server; \
    go build -ldflags "$flags" -o /out/dbcleanup ./cmd/dbcleanup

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
