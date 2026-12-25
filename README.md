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
3. On **Invoices**, search for `juniper`, enter `riv` or `07` in **Salesperson**, and enter `pad-01` in **Item code (SKU)**. Click **Apply filters** to see invoice `000101` and **$30.00** in matching item sales. Open the invoice to see its full **$100.00** total. The salesperson filter matches any part of a name or number (try `nw` for `NW024`). The SKU filter matches a complete code regardless of case.
4. Search for `no-such-customer` to see the empty state, then click **Clear all filters and search** to restore the full list.
5. Open **Inactive customers**. The cutoff defaults to one year ago and uses each customer's latest purchase invoice. Try `2026-05-18`: Larkspur Books qualifies because its latest purchase was on May 18. Its May 22 credit still appears in its history and reduces total sales, but does not reset inactivity.
6. Click **Morgan Chen** on the invoice list or an invoice detail page to see all of Morgan's invoices, newest first. Apply `2026-05-18` through `2026-05-22` to see two invoices and **$60.00** in sales after the credit. On both history pages, dates are inclusive and either date can be left blank.
7. Open **Sales map**. The national panel shows **8 invoices** and **$335.00** in net sales, including **1 off-map invoice**. Click **Oregon** for **4 invoices** across two ZIPs, then click Portland's larger circle (or **97201** in the ZIP list) for **3 invoices** and **$193.00**. The breadcrumb keeps salesperson, date, and sales-source filters as you move back up.
8. Open the **Sales source** dropdown, choose `NORTH`, `DIRECT`, or both, and click **Apply filters**. A linked Larkspur invoice and credit appear under either source and count once each when both are selected. Select **(Blank)** explicitly to see documents with a blank source. Leaving all options unchecked shows all reportable sources. Source selections carry across reports and are separate from account permissions.

## Demo map data

The map runs locally without any external browser requests. State outlines come from [U.S. Atlas v3.0.1](https://github.com/topojson/us-atlas/tree/v3.0.1), which redistributes 2017 Census cartographic boundaries. The [license](cmd/demo/mapdata/LICENSE-us-atlas) is included. ZIP points come from the local [DataHub ZCTA snapshot](reference/geography/zcta.csv), version `2026.0.0`, derived from the U.S. Census Bureau's public-domain 2026 Gazetteer and 2020 ZCTA-to-county relationship file. Each point represents an approximate ZIP area, and the map only plots a historical U.S. ship-to with a matching state and ZIP5.

To regenerate the checked-in SVG paths and points from the same sources, use Node.js and npm:

```sh
work="$(mktemp -d)"
npm install --prefix "$work" d3-dsv@3.0.1 d3-geo@3.1.1 topojson-client@3.1.0 us-atlas@3.0.1
cp cmd/demo/mapdata/generate.mjs "$work/"
node "$work/generate.mjs" "$work/node_modules/us-atlas/states-10m.json" \
  reference/geography/zcta.csv > cmd/demo/mapdata/us.json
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

Pass the original data-only `.xlsx` workbooks, starting with the revised 2021 export. The command streams their sheets, infers the alternating label/value mapping, calculates full invoice totals, and outputs a JSON report. It creates and removes its own private SQLite staging database.

```sh
go run ./cmd/import-dry-run data_exports/InvoiceDeail_CUSTOM-2021.xlsx
```

Audit one annual batch at a time. Use a workbook baseline or a migrated private database containing prior batches to check overlaps and resolve apply-to references across years.

For an overlap check, pass one or more `-baseline existing.xlsx` options before the incoming paths. The baseline is a separate set of workbooks representing already-known invoices; without it, all valid invoices count as new. For a reviewed incoming mapping override, use `-map ItemCode=46` (one-based value column) before the paths. The report shows the effective mapping per sheet. Invalid input or a conflicting invoice blocks the batch; the compiled command exits 1 for a blocked batch and 2 for an operational error.

Defaults are three decimal places for quantity, six for unit price, and two for `ExtensionAmt`. Change them for a standalone workbook audit with `-quantity-scale`, `-price-scale`, or `-amount-scale`; the tool rejects values it cannot represent exactly. If the system temp volume is small, use `-temp-dir` with a private directory on a volume with room for unpacked worksheet XML and SQLite staging.

The importer currently groups revised exports by `InvoiceType` plus `InvoiceNo`. The ERP cannot export a permanent transaction ID, and the pair may repeat for separate transactions such as multiple adjustments. Conflicting headers block the batch; separate transactions with identical exported headers can be grouped together. `IN` and `CM` determine invoice and credit classification independently of the amount. Debit memos (`DM`) and adjustments (`AD`) contribute their signed amounts to net sales and do not reset purchase inactivity. Unknown types are counted separately and stored without reporting access. The original format without `InvoiceType` still uses the full-total sign fallback; an overlap between legacy and revised numbering requires review. A populated bill-to snapshot replaces an entirely blank one on the same revised document, with every item line retained. Competing populated bill-to snapshots or conflicting line sources block the batch.

Apply-to references match typed invoices in the same A/R division and customer. A link does not imply a full reversal: both documents contribute their actual signed amounts. The `linkage` report distinguishes inherited sources, cross-source pairs, unmatched credits, references requiring review, unmapped types, and earlier stored credits newly linked by the batch.

## Commit to a private test database

Create a new test database outside the served app and repository, with the same Goose migrations used by the demo:

```sh
work="$(mktemp -d)"
(umask 077; touch "$work/history.sqlite")
goose -dir db/migrations -env=none sqlite3 "$work/history.sqlite" up
go run ./cmd/import-dry-run -database "$work/history.sqlite" -commit data_exports/InvoiceDeail_CUSTOM-2021.xlsx
```

The command prints the preview and waits for the exact word `commit`. It reuses the validated staging data, acquires SQLite's write lock, and checks for conflicts again. It skips unchanged documents and atomically commits new documents, signed totals, lines, verified links, source scopes, and the audit entry. Rechecking links also lets a credit inherit a newly imported invoice's source.

The importer preserves the original source and stores the effective source separately. `order_sales_sources` contains the reporting scopes for each document: `''` represents **(Blank)**, and no row means the document is held for review. For verified cross-source pairs, both source codes have access to both documents. Reporting must check this relation with `EXISTS` or an equivalent deduplicated scope so documents count once. The synthetic demo does not implement account-based reporting permissions.

Use `-database` without `-commit` to compare read-only. A database target uses the schema's fixed 3/6/2 scales and cannot be combined with `-baseline`. Keep the test database private and separate from the synthetic demo.
