#!/bin/sh

set -eu

env_file=${1:-.env}
template=${2:-.env.example}

if [ ! -f "$env_file" ]; then
	cp "$template" "$env_file"
fi

read_value() {
	awk -v key="$1" 'index($0, key "=") == 1 { value = substr($0, length(key) + 2) } END { print value }' "$env_file"
}

set_value() {
	key=$1
	value=$2
	tmp=$(mktemp "${env_file}.tmp.XXXXXX")
	trap 'rm -f "$tmp"' 0 1 2 15
	awk -v key="$key" -v value="$value" '
		BEGIN { updated = 0 }
		index($0, key "=") == 1 { if (!updated) print key "=" value; updated = 1; next }
		{ print }
		END { if (!updated) print key "=" value }
	' "$env_file" > "$tmp"
	mv "$tmp" "$env_file"
	trap - 0 1 2 15
}

if [ -z "$(read_value API_KEY_PREFIX)" ]; then
	set_value API_KEY_PREFIX gbp
fi

if [ -z "$(read_value OAUTH_STATE_ENCRYPTION_KEY)" ] || [ -z "$(read_value API_KEY_HASH_PEPPER)" ]; then
	command -v openssl >/dev/null 2>&1 || {
		echo "openssl is required to generate development secrets" >&2
		exit 1
	}
fi

if [ -z "$(read_value OAUTH_STATE_ENCRYPTION_KEY)" ]; then
	set_value OAUTH_STATE_ENCRYPTION_KEY "$(openssl rand -base64 32 | tr -d '\n')"
fi

if [ -z "$(read_value API_KEY_HASH_PEPPER)" ]; then
	set_value API_KEY_HASH_PEPPER "$(openssl rand -base64 32 | tr -d '\n')"
fi
