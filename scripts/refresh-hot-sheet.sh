#!/bin/sh
# Preview a full Sage inventory workbook and prompt to replace the Hot Sheet snapshot.
set -eu

if [ "$#" -ne 1 ]; then
    printf 'Usage: %s inventory-workbook.xlsx\n' "$0" >&2
    exit 2
fi

CDPATH='' cd -- "$(dirname -- "$0")/.."
exec go run ./cmd/import-inventory -database .local/history.sqlite -commit -- "$1"
