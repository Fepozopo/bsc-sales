# BSC Sales Explorer

BSC Sales Explorer shows invoices, customer and salesperson histories, inactive customers, and sales by historical ship-to ZIP.

## Run the local server

Use Go 1.27.5 or newer. Pass the path to an existing, migrated SQLite database with owner-only permissions:

```sh
go run ./cmd/server -database /path/to/private/history.sqlite
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080). Press Ctrl+C to stop. The server opens the database read-only and binds to loopback until sign-in and access controls are in place. It neither runs migrations nor loads a test fixture or reads Excel files.

## Reporting filters

- **Invoices** supports an exact customer or invoice number, a partial customer name, a partial salesperson name or number, and a complete case-insensitive SKU. Invoice lists show 50 at a time, newest first; the count and sales total include every match. The item filter sums matching lines; opening the document shows its full total and all lines. When an exported invoice number is reused, the report links include the ERP document type.
- **Customer history** can be narrowed by ship-to address and inclusive dates. **Inactive customers** uses the latest purchase within the selected sales sources; credits, debit memos, and adjustments do not reset inactivity.
- **Sales source** supports multiple selections, including **(Blank)**. Leaving all options unchecked shows all reportable sources. The selection carries across reports and map drill-downs. Linked documents appear once each even if both sources are selected. This is a reporting filter; account permissions are not yet implemented.
- **Sales map** starts with a state overview shaded by mapped invoice count. A state shows 50 ZIPs at a time, ranked by invoice count, and a ZIP shows 50 invoices at a time. Paging the ZIP list or invoice list does not change the geographic totals. National totals still include invoices that cannot be mapped.

## Map data

The map runs locally without any external browser requests. State outlines come from [U.S. Atlas v3.0.1](https://github.com/topojson/us-atlas/tree/v3.0.1), which redistributes 2017 Census cartographic boundaries. The [license](internal/web/mapdata/LICENSE-us-atlas) is included. ZIP points come from the local [DataHub ZCTA snapshot](reference/geography/zcta.csv), version `2026.0.0`, derived from the U.S. Census Bureau's public-domain 2026 Gazetteer and 2020 ZCTA-to-county relationship file. Each point represents an approximate ZIP area, and the map only plots a historical U.S. ship-to with a matching state and ZIP5.

To regenerate the checked-in SVG paths and points from the same sources, use Node.js and npm:

```sh
work="$(mktemp -d)"
npm install --prefix "$work" d3-dsv@3.0.1 d3-geo@3.1.1 topojson-client@3.1.0 us-atlas@3.0.1
cp internal/web/mapdata/generate.mjs "$work/"
node "$work/generate.mjs" "$work/node_modules/us-atlas/states-10m.json" \
  reference/geography/zcta.csv > internal/web/mapdata/us.json
```

## Development checks

```sh
go test ./...
go vet ./...
```

Install the [Goose CLI](https://pressly.github.io/goose/) for tests and database migrations:

```sh
go install github.com/pressly/goose/v3/cmd/goose@v3.30.2
export PATH="$(go env GOPATH)/bin:$PATH"
```

The reporting tests load `internal/web/testdata/seed.sql` into disposable SQLite databases. Generated sqlc code is checked in. After changing `db/migrations/` or `db/queries.sql`, regenerate it from the repository root:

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
go run ./cmd/import-sales -database "$work/history.sqlite" -commit data_exports/InvoiceDeail_CUSTOM-2021.xlsx
```

The command prints the preview and waits for the exact word `commit`. It reuses the validated staging data, acquires SQLite's write lock, and checks for conflicts again. It skips unchanged documents and atomically commits new documents, signed totals, lines, verified links, source scopes, and the audit entry. Rechecking links also lets a credit inherit a newly imported invoice's source.

The importer preserves the original source and stores the effective source separately. `order_sales_sources` contains the reporting scopes for each document: `''` represents **(Blank)**, and no row means the document is held for review. For verified cross-source pairs, both source codes have access to both documents. Reporting checks this relation with `EXISTS` so documents count once.

Use `-database` without `-commit` to compare read-only. A database target uses the schema's fixed 3/6/2 scales and cannot be combined with `-baseline`.

## Import salesperson names

Use the ERP's `Salesperson No.,Name` CSV with an existing migrated private database. This works before or after importing invoices:

```sh
go run ./cmd/import-salespeople -database /path/to/private/history.sqlite data_exports/salespersons.csv
go run ./cmd/import-salespeople -database /path/to/private/history.sqlite -commit data_exports/salespersons.csv
```

The first command is a read-only preview. Review new codes, placeholders that would get names, name changes, and how many stored document groups would still show only a code. The second command previews again and asks you to type `commit` before applying changes in one transaction.

Codes are matched as text, preserving case and leading zeros. The import rejects duplicate codes and malformed rows. It adds new codes with nonblank names and updates existing names. Blank names and codes omitted from the CSV leave existing rows alone. Later invoice imports retain loaded names and use the code for any salesperson without a name. Keep the CSV private alongside the invoice exports.
