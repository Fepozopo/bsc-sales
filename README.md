# BSC Sales Explorer

BSC Sales Explorer shows invoices, customer and salesperson histories, inactive customers, sales trends, and sales by historical ship-to ZIP.

## Run the local server

Use Go 1.27.5 or newer. Pass the path to an existing, migrated SQLite database with owner-only permissions:

```sh
go run ./cmd/server -local-preview -database /path/to/private/history.sqlite
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080). Press Ctrl+C to stop. This explicit preview mode has no sign-in. The server binds to loopback and opens the sales database read-only.

## Test Google sign-in locally

1. In [Google Auth Platform](https://console.cloud.google.com/auth/overview), configure the app's branding and audience. Choose **External** if testers use Google accounts outside your Google Workspace organization, and add test users in Google if your app's testing configuration requires it.
2. Under **Clients**, create an OAuth client of type **Web application**. Add `http://localhost:8080/auth/google/callback` as an **Authorized redirect URI**, then download the client JSON file.
3. Move the downloaded file out of `Downloads` and save it as `~/.config/bsc-sales/google-oauth-client.json`, outside the repository. The file contains the client secret; keep it private. On macOS, you can set owner-only permissions with `chmod 700 ~/.config/bsc-sales` for the directory and `chmod 600 ~/.config/bsc-sales/google-oauth-client.json` for the file.

### Start or restart the server with Google sign-in

Stop the old server with Ctrl+C. From the repository root, run the following. It uses `jq` (`brew install jq` if needed) to read the credentials from the downloaded JSON without copying secret values into your shell history:

```sh
(
  oauth_json="$HOME/.config/bsc-sales/google-oauth-client.json"
  GOOGLE_CLIENT_ID="$(jq -er '.web.client_id' "$oauth_json")" &&
  GOOGLE_CLIENT_SECRET="$(jq -er '.web.client_secret' "$oauth_json")" &&
  export GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET &&
  go run ./cmd/server -database .local/history.sqlite -access-db .local/access.sqlite
)
```

Open [http://localhost:8080](http://localhost:8080), using `localhost` rather than `127.0.0.1` so the callback matches. Approvals persist in `.local/access.sqlite`; you don’t need to reapprove accounts after restarting.

### Manage Google accounts and sales-source grants

From the repository root, approve the exact Google sign-in email:

```sh
go run ./cmd/manage-access -access-db .local/access.sqlite approve teammate@example.com
```

For a Google Account created with an email that Google does not host, have the teammate try signing in and send the **Google account ID** displayed on the access-denied page through a trusted work channel. Bind the confirmed ID to their approval:

```sh
go run ./cmd/manage-access -access-db .local/access.sqlite \
  -google-account-id ACCOUNT_ID approve teammate@example.com
```

For Gmail and Google Workspace identities, the app binds the approved address to the Google account ID on first sign-in. To revoke an approval and invalidate its sessions:

```sh
go run ./cmd/manage-access -access-db .local/access.sqlite revoke teammate@example.com
```

New and existing approvals without a grant can sign in but see no sales data. List approved accounts and their grants, then assign the exact, case-sensitive ERP source codes each account can see:

```sh
go run ./cmd/manage-access -access-db .local/access.sqlite list
go run ./cmd/manage-access -access-db .local/access.sqlite \
  -source OAT -source BSC set-sources teammate@example.com
```

`set-sources` replaces the entire grant. Use `-source=` to include **(Blank)**, `-all-sources` to grant all reportable sources, or no source flags to clear the grant. Existing sessions use the updated grant on their next request. Use synthetic data when testing access with other people.

## Reporting filters

- **Invoices** supports an exact customer or invoice number, a partial customer name, a partial salesperson name or number, and a complete case-insensitive SKU. Invoice lists show 50 at a time, newest first; the count and sales total include every match. The item filter sums matching lines; opening the document shows its full total and all lines. When an exported invoice number is reused, the report links include the ERP document type.
- **Customer history** can be narrowed by ship-to address and inclusive dates. **Inactive customers** uses the latest purchase within the selected sales sources; credits, debit memos, and adjustments do not reset inactivity.
- **Sales source** supports multiple selections from the account's available sources. Leaving all options unchecked shows all reportable documents the account can see. The selection carries across reports and map drill-downs and can only narrow access. Linked documents appear once each even if both sources are selected.
- **Sales map** starts with a state overview shaded by mapped invoice count. A state shows 50 ZIPs at a time, ranked by invoice count, and a ZIP shows 50 invoices at a time. Paging the ZIP list or invoice list does not change the geographic totals. National totals still include invoices that cannot be mapped.
- **Sales Trends** compares two visible years with a chart and exact monthly net sales, including credits and adjustments. It uses the latest confirmed invoice coverage date and matches partial-year cutoffs across both years. Until an import confirms coverage, the page explains that a confirmed date is needed before it can show a comparison. The URL retains both years and any selected sales sources.

## Server logs

The server writes structured JSON to stderr. It records startup and shutdown, server errors, unsuccessful Google sign-ins, Hot Sheet download outcomes, and requests that take at least one second. Request events include the matched route pattern, elapsed milliseconds, HTTP status when available, and the request ID also returned in `X-Request-ID`. Ordinary fast page views aren’t logged.

Request logs omit raw URLs, query strings, account and sales record identifiers, cookie values, and OAuth codes and tokens. If a reverse proxy is added for the pilot, configure its logs separately to omit those details and let the host capture and rotate the server’s stderr.

## Map data

The map runs locally without any external browser requests. State outlines come from [U.S. Atlas v3.0.1](https://github.com/topojson/us-atlas/tree/v3.0.1), which redistributes 2017 Census cartographic boundaries. The [license](internal/web/mapdata/LICENSE-us-atlas) is included. ZIP points come from the local [DataHub ZCTA snapshot](reference/geography/zcta.csv), version `2026.0.0`, derived from the U.S. Census Bureau's public-domain 2026 Gazetteer and 2020 ZCTA-to-county relationship file. Each point represents an approximate ZIP area, and the map only plots a historical U.S. ship-to with a matching state and ZIP5.

To regenerate the checked-in SVG paths and points from the same sources, run this from the repository root with Node.js and npm. The temporary directory is removed when the subshell exits, including if a command fails.

```sh
(
  work="$(mktemp -d)" || exit
  trap 'rm -rf -- "$work"' EXIT
  npm install --prefix "$work" d3-dsv@3.0.1 d3-geo@3.1.1 topojson-client@3.1.0 us-atlas@3.0.1 || exit
  cp internal/web/mapdata/generate.mjs "$work/" || exit
  node "$work/generate.mjs" "$work/node_modules/us-atlas/states-10m.json" \
    reference/geography/zcta.csv > internal/web/mapdata/us.json || exit
)
```

## Development checks

```sh
go test ./...
go test -race ./...
go vet ./...
golangci-lint run ./...
```

Install the [Goose CLI](https://pressly.github.io/goose/) for tests and database migrations:

```sh
go install github.com/pressly/goose/v3/cmd/goose@v3.30.2
export PATH="$(go env GOPATH)/bin:$PATH"
```

The reporting tests load `internal/web/testdata/seed.sql` into disposable SQLite databases. Generated sqlc code is checked in. After changing a migration or query under `db/`, regenerate it from the repository root:

```sh
go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
sqlc generate
```

SQLite stores quantities in thousandths of a unit, unit prices in millionths of a dollar, and extensions and invoice totals in USD cents. Sales use the signed extension amount (`ExtensionAmt`), including credits; the app doesn't recompute it from quantity and unit price.

## Dry-run an ERP export

Pass the original data-only `.xlsx` workbooks, starting with the revised 2021 export. The command streams their sheets, infers the alternating label/value mapping, calculates full invoice totals, and outputs a JSON report. It creates and removes its own private SQLite staging database.

```sh
go run ./cmd/import-sales data_exports/InvoiceDeail_CUSTOM-2021.xlsx
```

Audit one annual batch at a time. Use a workbook baseline or a migrated private database containing prior batches to check overlaps and resolve apply-to references across years.

For an overlap check, pass one or more `-baseline existing.xlsx` options before the incoming paths. The baseline is a separate set of workbooks representing already-known invoices; without it, all valid invoices count as new. For a reviewed incoming mapping override, use `-map ItemCode=46` (one-based value column) before the paths. The report shows the effective mapping per sheet. Invalid input or a conflicting invoice blocks the batch; the compiled command exits 1 for a blocked batch and 2 for an operational error.

Defaults are three decimal places for quantity, six for unit price, and two for `ExtensionAmt`. Change them for a standalone workbook audit with `-quantity-scale`, `-price-scale`, or `-amount-scale`; the tool rejects values it cannot represent exactly. If the system temp volume is small, use `-temp-dir` with a private directory on a volume with room for unpacked worksheet XML and SQLite staging.

The importer currently groups revised exports by `InvoiceType` plus `InvoiceNo`. The ERP cannot export a permanent transaction ID, and the pair may repeat for separate transactions such as multiple adjustments. Conflicting headers block the batch; separate transactions with identical exported headers can be grouped together. `IN` and `CM` determine invoice and credit classification independently of the amount. Debit memos (`DM`) and adjustments (`AD`) contribute their signed amounts to net sales and do not reset purchase inactivity. Unknown types are counted separately and stored without reporting access. The original format without `InvoiceType` still uses the full-total sign fallback; an overlap between legacy and revised numbering requires review. A populated bill-to snapshot replaces an entirely blank one on the same revised document, with every item line retained. Competing populated bill-to snapshots or conflicting line sources block the batch.

Apply-to references match typed invoices in the same A/R division and customer. A link does not imply a full reversal: both documents contribute their actual signed amounts. The `linkage` report distinguishes inherited sources, cross-source pairs, unmatched credits, references requiring review, unmapped types, and earlier stored credits newly linked by the batch.

## Commit to a private test database

Create a new private database outside the repository and apply the Goose migrations:

```sh
work="$(mktemp -d)"
(umask 077; touch "$work/history.sqlite")
goose -dir db/migrations -env=none sqlite3 "$work/history.sqlite" up
go run ./cmd/import-sales -database "$work/history.sqlite" -commit -no-coverage-change data_exports/InvoiceDeail_CUSTOM-2021.xlsx
```

The command prints the preview and waits for the exact word `commit`. It reuses the validated staging data, acquires SQLite's write lock, and checks for conflicts again. It skips unchanged documents and atomically commits new documents, signed totals, lines, verified links, source scopes, and the audit entry. Rechecking links also lets a credit inherit a newly imported invoice's source.

The test import leaves the invoice coverage date unset. To add invoices to the database the server already uses, see [Update invoice data](#update-invoice-data).

The importer preserves the original source and stores the effective source separately. `order_sales_sources` contains the reporting scopes for each document: `''` represents **(Blank)**, and no row means the document is held for review. For verified cross-source pairs, both source codes have access to both documents. Reporting checks this relation with `EXISTS` so documents count once.

Use `-database` without `-commit` to compare read-only. A database target uses the schema's fixed 3/6/2 scales and cannot be combined with `-baseline`.

## Update invoice data

From the repository root, use the existing private reporting database you pass to the server’s `-database` flag. Substitute the path to your new data-only ERP export and the last day you can confirm invoice data is complete through.

```sh
db=".local/history.sqlite"
export_file="/path/to/new-invoices.xlsx"
through="YYYY-MM-DD"

goose -dir db/migrations -env=none sqlite3 "$db" up
go run ./cmd/import-sales -database "$db" "$export_file"
go run ./cmd/import-sales -database "$db" -commit -complete-through "$through" "$export_file"
```

Review the read-only preview for new, unchanged, or conflicting invoices. The commit command previews the batch again and asks you to type `commit` before writing. If the export spans several workbooks, pass them together to both commands. Overlapping exports are fine when they include the complete set of lines for each invoice: unchanged invoices are skipped, and conflicting invoices block the batch.

Every commit requires one coverage choice. Use `-complete-through` only when you can confirm the database covers the entire day. For a backfill or partial export that doesn’t establish coverage, replace `-complete-through "$through"` with `-no-coverage-change`. You can also replay an unchanged export to confirm coverage without adding invoices. Failed commits leave coverage unchanged, and an older date cannot move it backward.

## Refresh the Hot Sheet

Apply the Goose migrations to the private reporting database, then preview and commit the full Sage **Item Listing With Sales History** workbook:

```sh
go run ./cmd/import-inventory -database /path/to/private/history.sqlite IM_ItemListingWithSalesHist.xlsx
go run ./cmd/import-inventory -database /path/to/private/history.sqlite -commit IM_ItemListingWithSalesHist.xlsx
```

The preview shows the Sage I/M date, SKU counts by product line, and additions/removals. Type `commit` to publish the validated full snapshot. An older report cannot replace a newer one. The web server reads the snapshot without write access.

Open **Hot Sheet** to download one assigned product line. Grants are `21 → 2021`, `ASC → ASC`, `BJP → BJP`, `BSC → BAS`, `GTG → GTG`, `OAT → OAT`, and `SM → SMD`. An all-sources grant includes all seven lines.

The Hot Sheet shows one shared date when the inventory snapshot and confirmed invoice coverage agree, and both dates when they differ. MTO uses complete months from January 2021 through the earlier date. Before an invoice import confirms coverage, the Hot Sheet labels its assumption that invoices are current through the inventory snapshot date. MTO uses shipped units from `IN` invoices across the warehouse, including kit components; credit memos, debit memos, and adjustments do not supply shipment demand. **Proposed PO Units** is an Excel what-if input.

## Import salesperson names

Use the ERP's `Salesperson No.,Name` CSV with an existing migrated private database. This works before or after importing invoices:

```sh
go run ./cmd/import-salespeople -database /path/to/private/history.sqlite data_exports/salespersons.csv
go run ./cmd/import-salespeople -database /path/to/private/history.sqlite -commit data_exports/salespersons.csv
```

The first command is a read-only preview. Review new codes, placeholders that would get names, name changes, and how many stored document groups would still show only a code. The second command previews again and asks you to type `commit` before applying changes in one transaction.

Codes are matched as text, preserving case and leading zeros. The import rejects duplicate codes and malformed rows. It adds new codes with nonblank names and updates existing names. Blank names and codes omitted from the CSV leave existing rows alone. Later invoice imports retain loaded names and use the code for any salesperson without a name. Keep the CSV private alongside the invoice exports.
