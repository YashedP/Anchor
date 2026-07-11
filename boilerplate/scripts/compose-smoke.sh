#!/bin/sh

set -eu

source_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
work_dir=$(mktemp -d)
project_name="boilerplate-smoke-$$"

cleanup() {
	if [ -f "$work_dir/compose.yaml" ]; then
		(cd "$work_dir" && COMPOSE_PROJECT_NAME="$project_name" docker compose down --volumes --remove-orphans >/dev/null 2>&1) || true
	fi
	rm -rf "$work_dir"
}
trap cleanup 0 1 2 15

git -C "$source_dir" archive HEAD | tar -x -C "$work_dir"
cd "$work_dir"

COMPOSE_PROJECT_NAME="$project_name" make setup
COMPOSE_PROJECT_NAME="$project_name" docker compose up -d --wait --wait-timeout 120
COMPOSE_PROJECT_NAME="$project_name" docker compose exec -T boilerplate ./dbcleanup -batch-size=10 -max-batches=1
