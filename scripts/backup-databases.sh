#!/bin/sh
# Back up both live SQLite databases and print the verified backup directory.
# Optionally pass an existing destination directory; the default is $HOME.
set -eu
umask 077

if [ "$#" -gt 1 ]; then
    printf 'Usage: %s [destination-directory]\n' "$0" >&2
    exit 2
fi

repo=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd -P)
destination=$(CDPATH='' cd -- "${1:-$HOME}" && pwd -P)
backup_dir=$(mktemp -d "$destination/bsc-sales-backup-$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")
# A failed or interrupted run must not leave a partial pair for upload.
trap 'rm -rf -- "$backup_dir"' EXIT
trap 'exit 1' HUP INT TERM
cd -- "$backup_dir"

for db in history.sqlite access.sqlite; do
    source_db="$repo/.local/$db"
    if [ ! -s "$source_db" ]; then
        printf 'Missing or empty source database: %s\n' "$source_db" >&2
        exit 1
    fi
    # SQLite's online backup includes committed WAL changes without stopping the app.
    sqlite3 -init /dev/null -readonly -bail "$source_db" '.timeout 5000' ".backup $db"
    # Switch only the copy out of WAL mode so it can be transferred as one file.
    if [ ! -s "$db" ] ||
        [ "$(sqlite3 -init /dev/null -bail "$db" 'PRAGMA journal_mode=DELETE;')" != delete ] ||
        [ "$(sqlite3 -init /dev/null -readonly -bail "$db" 'PRAGMA integrity_check;')" != ok ]; then
        printf 'Backup verification failed for %s.\n' "$db" >&2
        exit 1
    fi
    # SQLite can leave a shared-memory sidecar after the copy leaves WAL mode.
    rm -f -- "$db-wal" "$db-shm"
done

trap - EXIT HUP INT TERM
printf 'Verified backups: %s\n' "$backup_dir"
