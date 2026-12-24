# BSC Sales Explorer

The local demo shows invoices, customer invoice and item histories, and filtered sales totals using fictional data.

## Run the demo

Use Go 1.27.5 or newer and install the [Goose CLI](https://pressly.github.io/goose/) with SQLite support. From the repository root:

```sh
go install github.com/pressly/goose/v3/cmd/goose@v3.30.2
export PATH="$(go env GOPATH)/bin:$PATH"
go run ./cmd/demo
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080). Press Ctrl+C to stop. Each run creates a fresh temporary database, applies Goose migrations, and loads `cmd/demo/seed.sql`. The app removes the database on normal shutdown. It only listens on `127.0.0.1` and doesn't need `data_exports/`. Keep this unauthenticated demo local and use synthetic data only.

## Walkthrough

1. Enter `juniper`, customer `00042`, or invoice `000101` in **Quick search** and click **Apply filters**. Open invoice **000101** for its complete lines and ship-to details.
2. Click **Juniper Paper Co.** from the list or invoice. Choose **Suite 100** and click **Apply filters**. Both Juniper Receiving and Juniper Studio invoices belong to that suite. The Suite 200 invoice drops out of both histories, **Latest invoice** changes to `2026-05-09`, and **Total sales** shows **$118.00**. Add a **From date** of `2026-05-09` to narrow both histories and bring the total to **$18.00**.
3. On **Invoices**, search for `juniper`, enter `riv` or `007` in **Salesperson**, and enter `PAD-01` in **Item code (SKU)**. Click **Apply filters** to see invoice `000101` and **$30.00** in matching item sales. Open the invoice to see its full **$100.00** total. The salesperson filter also works on its own and can be combined with date filters.
4. Search for `no-such-customer` to see the empty state, then click **Clear all filters and search** to restore the full list.
5. Open **Inactive customers**. The cutoff defaults to one year ago and uses each customer's latest purchase invoice. Try `2026-05-18`: Larkspur Books qualifies because its latest purchase was on May 18. Its May 22 credit still appears in its history and reduces total sales, but does not reset inactivity.
6. Click **Morgan Chen** on the invoice list or an invoice detail page to see all of Morgan's invoices, newest first. Apply `2026-05-18` through `2026-05-22` to see two invoices and **$60.00** in sales after the credit. On both history pages, dates are inclusive and either date can be left blank.
7. Open **Sales map**. The national panel shows **8 invoices** and **$335.00** in net sales, including **1 off-map invoice**. Click **Oregon** for **4 invoices** across two ZIPs, then click Portland's larger circle (or **97201** in the ZIP list) for **3 invoices** and **$193.00**. The breadcrumb keeps salesperson and date filters as you move back up.

## Demo map data

The map runs locally without any external browser requests. State outlines come from [U.S. Atlas v3.0.1](https://github.com/topojson/us-atlas/tree/v3.0.1), which redistributes 2017 Census cartographic boundaries. The [license](cmd/demo/mapdata/LICENSE-us-atlas) is included. ZIP points are approximate locations for the demo fixtures and are not a production ZIP database.

To regenerate the checked-in SVG paths and points from the same sources, use Node.js and npm:

```sh
work="$(mktemp -d)"
npm install --prefix "$work" d3-geo@3.1.1 topojson-client@3.1.0 us-atlas@3.0.1
cp cmd/demo/mapdata/generate.mjs "$work/"
node "$work/generate.mjs" "$work/node_modules/us-atlas/states-10m.json" > cmd/demo/mapdata/us.json
```

## Development checks

```sh
go test ./...
go vet ./...
```

The tests use Goose and fresh SQLite databases. Generated sqlc code is checked in. After changing `db/migrations/` or `db/queries.sql`, regenerate it from the repository root:

```sh
go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
sqlc generate
```

SQLite stores quantities in thousandths of a unit, unit prices in millionths of a dollar, and extensions and invoice totals in USD cents. Sales use the signed extension amount (`ExtensionAmt`), including credits; the app doesn't recompute it from quantity and unit price.

## Dry-run an ERP export

Pass the original data-only `.xlsx` workbooks together as one batch. The command streams their sheets, infers the alternating label/value mapping, calculates full invoice totals, and outputs a JSON report. It creates and removes its own private SQLite staging database; it never opens the demo or reporting database.

```sh
go run ./cmd/import-dry-run data_exports/InvoiceDeail_CUSTOM-2020.xlsx
```

For the current set of annual exports, run them as one batch with `go run ./cmd/import-dry-run data_exports/InvoiceDeail_CUSTOM-*.xlsx`. The files currently need ERP reconciliation before the full batch can pass; see `PLAN.md`.

For an overlap check, pass one or more `-baseline existing.xlsx` options before the incoming paths. The baseline is a separate set of workbooks representing already-known invoices; without it, all valid invoices count as new. For a reviewed incoming mapping override, use `-map ItemCode=46` (one-based value column) before the paths. The report shows the effective mapping per sheet. Invalid input or a conflicting invoice blocks the batch; the compiled command exits 1 for a blocked batch and 2 for an operational error.

Defaults are three decimal places for quantity, six for unit price, and two for `ExtensionAmt`. Change them for a standalone workbook audit with `-quantity-scale`, `-price-scale`, or `-amount-scale`; the tool rejects values it cannot represent exactly. A negative invoice total is a credit, and a zero total is a purchase. Blank sales sources are accepted and counted separately; all lines of each invoice must agree on the sales source. If the system temp volume is small, use `-temp-dir` with a private directory on a volume with room for unpacked worksheet XML and SQLite staging.

## Commit to a private test database

Create a new test database outside the served app and repository, with the same Goose migrations used by the demo:

```sh
work="$(mktemp -d)"
(umask 077; touch "$work/history.sqlite")
goose -dir db/migrations -env=none sqlite3 "$work/history.sqlite" up
go run ./cmd/import-dry-run -database "$work/history.sqlite" -commit data_exports/InvoiceDeail_CUSTOM-2020.xlsx
```

The command prints the preview and waits for the exact word `commit`. It reuses the validated staging data, acquires SQLite's write lock, and checks for conflicts again. It skips unchanged invoices and commits new invoices, signed totals, lines, and the audit entry together. Use `-database` without `-commit` to compare read-only. A database target uses the schema's fixed 3/6/2 scales and cannot be combined with `-baseline`. Keep the test database private and separate from the synthetic demo.
