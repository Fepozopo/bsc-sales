#!/bin/sh
# Start the authenticated server with the repository's private local settings.
set -eu

CDPATH='' cd -- "$(dirname -- "$0")/.."
config=.local/cloudflare.env
if [ ! -r "$config" ]; then
    printf 'Missing %s. See README.md for the Cloudflare settings.\n' "$config" >&2
    exit 1
fi

# Source the operator's local file so it can use standard shell quoting.
. "./$config"
: "${CF_ACCESS_TEAM_DOMAIN:?Set CF_ACCESS_TEAM_DOMAIN in .local/cloudflare.env}"
: "${CF_ACCESS_AUD:?Set CF_ACCESS_AUD in .local/cloudflare.env}"
export CF_ACCESS_TEAM_DOMAIN CF_ACCESS_AUD

exec go run ./cmd/server -database .local/history.sqlite -access-db .local/access.sqlite
