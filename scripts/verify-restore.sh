#!/bin/sh
# Rehearse restoring a verified backup pair in scratch space without starting the server.
set -eu
umask 077

if [ "$#" -ne 1 ]; then
    printf 'Usage: %s backup-directory\n' "$0" >&2
    exit 2
fi

backup=$(CDPATH='' cd -- "$1" && pwd -P)
CDPATH='' cd -- "$(dirname -- "$0")/.."
restored=$(mktemp -d "${TMPDIR:-/tmp}/bsc-sales-restore.XXXXXX")
# Remove only the directory created by this run, including on failure or interruption.
trap 'rm -rf -- "$restored"' EXIT
trap 'exit 1' HUP INT TERM

# Check that a standalone copy is intact and contains the expected base table.
restore_copy() {
    db=$1
    table=$2
    if [ ! -f "$backup/$db" ] || [ ! -s "$backup/$db" ]; then
        printf 'Missing or empty backup file: %s\n' "$backup/$db" >&2
        exit 1
    fi
    copy="$restored/$db"
    cp "$backup/$db" "$copy"
    chmod 600 "$copy"
    if [ "$(sqlite3 -init /dev/null -readonly -bail "$copy" 'PRAGMA journal_mode;')" != delete ] ||
        [ "$(sqlite3 -init /dev/null -readonly -bail "$copy" 'PRAGMA integrity_check;')" != ok ]; then
        printf 'Expected an intact, standalone SQLite backup: %s\n' "$backup/$db" >&2
        exit 1
    fi
    sqlite3 -init /dev/null -readonly -bail "$copy" "SELECT 1 FROM $table LIMIT 0;"
}

restore_copy history.sqlite orders
restore_copy access.sqlite approved_cloudflare_accounts
goose -dir db/migrations -env=none sqlite3 "$restored/history.sqlite" up
if [ "$(sqlite3 -init /dev/null -bail "$restored/history.sqlite" 'PRAGMA journal_mode=WAL;')" != wal ]; then
    printf 'Could not enable WAL on the restored reporting database.\n' >&2
    exit 1
fi
go run ./cmd/server -check-databases -database "$restored/history.sqlite" -access-db "$restored/access.sqlite"

printf 'Restore verified: %s\n' "$backup"
