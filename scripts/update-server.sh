#!/bin/sh
# Pull, build, and restart the authenticated Sales Explorer service on the VM.
# Run as the checkout owner after configuring bsc-sales.service.
set -eu

CDPATH='' cd -- "$(dirname -- "$0")/.."
binary=.local/bsc-sales
service=bsc-sales.service

# Keep overlapping updates from changing the checkout or staging binary.
exec 9>.local/update-server.lock
if ! flock -n 9; then
    printf 'Could not acquire the server update lock.\n' >&2
    exit 1
fi

systemctl cat "$service" >/dev/null
git pull --ff-only
# Build beside the live binary so replacing it is atomic on the same filesystem.
go build -o "$binary.new" ./cmd/server
sudo -v
mv -f "$binary.new" "$binary"
sudo systemctl restart "$service"
