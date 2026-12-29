#!/bin/sh
# Preview invoice workbooks against the live reporting database and prompt to commit.
set -eu

# Print the required coverage choices and exit with a usage error.
usage() {
    printf 'Usage: %s --complete-through YYYY-MM-DD workbook.xlsx [more.xlsx ...]\n' "$0" >&2
    printf '       %s --no-coverage-change workbook.xlsx [more.xlsx ...]\n' "$0" >&2
    exit 2
}

case "${1:-}" in
    --complete-through)
        [ "$#" -ge 3 ] || usage
        through=$2
        shift 2
        set -- -complete-through "$through" -- "$@"
        ;;
    --no-coverage-change)
        [ "$#" -ge 2 ] || usage
        shift
        set -- -no-coverage-change -- "$@"
        ;;
    *) usage ;;
esac

CDPATH='' cd -- "$(dirname -- "$0")/.."
exec go run ./cmd/import-sales -database .local/history.sqlite -commit "$@"
