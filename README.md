# BSC Sales Explorer

BSC Sales Explorer shows invoices, customer and salesperson histories, inactive customers, sales trends, and sales by historical ship-to ZIP. It also provides a searchable item catalog and downloadable inventory Hot Sheets.

[Run locally](#run-the-local-server) · [Run with Cloudflare Access](#run-with-cloudflare-access) · [Backups and restores](#back-up-and-restore-the-databases) · [Reports](#reporting-filters) · [Import data](#import-and-update-data) · [Development checks](#development-checks)

## Run the local server

Use Go 1.27.5 or newer. Pass the path to an existing, migrated SQLite database with owner-only permissions. If you don't have one yet, see [Commit to a private test database](#commit-to-a-private-test-database).

```sh
go run ./cmd/server -local-preview -database /path/to/private/history.sqlite
```

Open [http://127.0.0.1:8080](http://127.0.0.1:8080). Press Ctrl+C to stop. This explicit preview mode has no sign-in. The server binds to loopback and opens the sales database read-only. Never point a tunnel at `-local-preview`.

## Run with Cloudflare Access

Sales Explorer uses Cloudflare Access with email one-time PINs for sign-in at [bscsalesexplorer.com](https://bscsalesexplorer.com/). Sales Explorer stores account approvals and sales-source grants separately in `.local/access.sqlite`.

### Configure Access and Tunnel

1. Create a [self-hosted Access application](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/self-hosted-public-app/) for the whole hostname with no path restriction.
2. In the app's login methods, turn off accepting all available identity providers and select only [One-time PIN](https://developers.cloudflare.com/cloudflare-one/integrations/identity-providers/one-time-pin/). Attach the **BSC Sales Explorer** Allow policy and list each authorized email as an exact Include rule. Leave Bypass and Service Auth policies out of the app. Record the team domain and the app's Application Audience (AUD) tag.
3. Configure the named Cloudflare Tunnel to route the hostname to `http://127.0.0.1:8080`. Under the route's origin settings, enable [Protect with Access](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/origin-parameters/#access), using the same team name and app AUD tag. Save the connector token in `.local/cloudflare-tunnel.token` with owner-only permissions. Git ignores `.local/`.

### Start the server and tunnel

If `.local/access.sqlite` already contains Cloudflare Access accounts, the server reuses it and upgrades its schema as needed, preserving approvals and sales-source grants. If the file does not exist, the server creates an empty access database with owner-only permissions. For a new database, follow [Enroll users and assign grants](#enroll-users-and-assign-grants).

Place the existing, migrated reporting database at `.local/history.sqlite`. To move to a new VM, use a verified [backup](#back-up-and-restore-the-databases) rather than reimporting the historical workbooks.

Save your team domain and AUD tag once in `.local/cloudflare.env`. This file is ignored by Git and loaded by the launch script as shell settings:

```sh
CF_ACCESS_TEAM_DOMAIN='https://your-team.cloudflareaccess.com'
CF_ACCESS_AUD='your-application-aud-tag'
```

Then start the authenticated server from the repository root:

```sh
./scripts/run-cloudflare.sh
```

Once the server is listening, start the tunnel from the repository root in a second terminal. The `--token-file` option requires `cloudflared` 2025.4.0 or newer:

```sh
cloudflared tunnel run --token-file .local/cloudflare-tunnel.token
```

Open [bscsalesexplorer.com](https://bscsalesexplorer.com/) to sign in. To stop serving the app, press Ctrl+C in the tunnel terminal, then in the server terminal.

### Update the server on the VM

After configuring `bsc-sales.service` to run the checkout's `.local/bsc-sales` binary with the authenticated settings above, run this on the VM as the checkout owner:

```sh
./scripts/update-server.sh
```

The script requires Go, Git, `flock` (from util-linux), and permission to restart the app service with `sudo`. It pulls with `--ff-only`, builds before replacing the executable, and restarts only `bsc-sales.service`. For a release with a reporting schema migration, use a maintenance window and a separate deployment procedure that [backs up both databases](#back-up-and-restore-the-databases) and applies the migration before starting the new release. After an update, sign in and open a known report.

### Enroll users and assign grants

Add the user's individual work email to the Cloudflare Allow policy. Pre-approve that same email in Sales Explorer and assign its grants before asking the user to sign in. A new approval starts with no grants.

```sh
go run ./cmd/manage-access -access-db .local/access.sqlite approve teammate@example.com
go run ./cmd/manage-access -access-db .local/access.sqlite -source BSC set-sources teammate@example.com
go run ./cmd/manage-access -access-db .local/access.sqlite list
```

The approval is `pending` until the first verified Cloudflare sign-in for that email. Sales Explorer then saves the subject automatically and `list` shows `bound`. If the same email later presents a different subject, revoke the old approval, verify who should have access, then approve the email again and reassign its grants.

`set-sources` replaces the entire grant. Use exact, case-sensitive source codes, `-source=` to include **(Blank)**, `-all-sources` to grant all reportable sources, or no source flags to clear the grant. The next request uses the new grants.

### Revoke access

```sh
go run ./cmd/manage-access -access-db .local/access.sqlite revoke teammate@example.com
```

The next request uses the updated approvals and grants. To remove sign-in access as well, remove the address from the Cloudflare Allow policy and revoke the user's active Access sessions. A PIN proves control of the mailbox, and the subject identifies a user record in the Cloudflare organization. If a mailbox changes hands, revoke both kinds of access before enrolling the replacement.

## Back up and restore the databases

Back up both files: `.local/history.sqlite` contains invoices, the inventory snapshot, and invoice coverage; `.local/access.sqlite` contains account approvals and sales-source grants. Back them up daily after the usual imports and take an extra backup before a schema migration or a large backfill. Start with 14 daily and four weekly copies, and verify a replacement before deleting older backups.

### Create a backup

With the `sqlite3` CLI installed, run this from the repository root as a user with access to both `.local` databases:

```sh
./scripts/backup-databases.sh
```

The script creates a timestamped private backup directory in `$HOME` by default. To stage it in a different existing directory, pass that path as the first argument.

SQLite's `.backup` captures a consistent copy of each database, including committed changes still in its write-ahead log. The server can keep running. The command switches only the backup copies out of WAL mode so each can be transferred as a standalone file. Copy `history.sqlite` and `access.sqlite` from the printed directory to protected off-host storage, such as a private, encrypted bucket with access limited to backup operators. Do not transfer any `-wal` or `-shm` files. Confirm both database files arrived before removing the VM's staging copies. A copy left on the VM won't help if the VM is lost.

### Restore and verify

To rehearse a restore without changing production, pass a directory containing both files from one backup run:

```sh
./scripts/verify-restore.sh "/path/to/bsc-sales-backup"
```

The script requires `sqlite3`, [Goose](#install-goose), and Go. It checks private temporary copies, applies pending reporting migrations to the copy, and checks that the server can open both databases and read access grants without starting HTTP or contacting Cloudflare. It removes the temporary copies on success, failure, or interruption. Run it against a downloaded backup to verify that the off-host copy is usable.

For an actual restore:

1. Restore both files from the same backup run into a fresh private directory. Leave the original files in place until recovery is verified. Set each restored file to `0600` and give ownership to the user that runs Sales Explorer. Run `PRAGMA integrity_check;` on each restored file and confirm both return `ok`.
2. Apply any pending Goose migrations to the restored reporting database before opening it with the deployed app version. Enable WAL on the restored reporting database with `sqlite3 /path/to/restored/history.sqlite 'PRAGMA journal_mode=WAL;'` and confirm it returns `wal`. If replacing files on the same VM, stop the server and any import or access-management commands before switching paths. Start Sales Explorer against the restored paths.
3. Before reopening the site to users, reconcile restored approvals and grants with the current intended access, especially revocations made after the backup. Verify a known invoice, the inventory and invoice coverage dates, and a sign-in with the expected sales-source permissions.

Test a restore before launch and periodically afterward. Saving a verified `history.sqlite` backup is also how to seed a new VM without replaying the historical Excel imports.

## Reporting filters

- **Invoices** supports an exact customer or invoice number, a partial customer name, a partial salesperson name or number, and a complete case-insensitive SKU. Invoice lists show 50 at a time, newest first; the count and sales total include every match. The item filter sums matching lines; opening the document shows its full total and all lines. When an exported invoice number is reused, the report links include the ERP document type.
- **Customer history** can be narrowed by ship-to address and inclusive dates. **Inactive customers** uses the latest purchase within the selected sales sources; credits, debit memos, and adjustments do not reset inactivity.
- **Sales source** supports multiple selections from the account's available sources. Leaving all options unchecked shows all reportable documents the account can see. The selection carries across reports and map drill-downs and can only narrow access. Linked documents appear once each even if both sources are selected.
- **Sales map** starts with a state overview shaded by mapped invoice count. A state shows 50 ZIPs at a time, ranked by invoice count, and a ZIP shows 50 invoices at a time. Paging the ZIP list or invoice list does not change the geographic totals. National totals still include invoices that cannot be mapped.
- **Sales Trends** compares two visible years with a chart and exact monthly net sales, including credits and adjustments. It uses the latest confirmed invoice coverage date and matches partial-year cutoffs across both years. Until an import confirms coverage, the page explains that a confirmed date is needed before it can show a comparison. The URL retains both years and any selected sales sources.
- **Items** searches the inventory catalog within the account's product-line grants. Item pages show inventory details when permitted and invoice history under the selected sales sources. An item linked from a visible invoice can still show its visible invoice history when the account has no grant for its inventory details.
- **Hot Sheet** downloads an Excel workbook for one assigned product line. The server handles one Hot Sheet download at a time. Up to three more can wait for 20 seconds; if the queue is full or the wait expires, the page asks the user to try again. Other reports do not wait in this queue. See [Refresh the Hot Sheet](#refresh-the-hot-sheet) for data and grant details.

## Server logs

The server writes structured JSON to stderr. It records startup and shutdown, server errors, rejected Cloudflare assertions and local approvals, Hot Sheet download outcomes, and requests that take at least one second. Request events include the matched route pattern, elapsed milliseconds, HTTP status when available, and the request ID also returned in `X-Request-ID`. Ordinary fast page views aren’t logged.

Request logs omit raw URLs, query strings, account and sales record identifiers, cookies, PINs, and authentication headers and tokens. Use Cloudflare Access logs to investigate PIN sign-in decisions.

## Import and update data

Run these commands from the repository root against an existing, migrated reporting database. On a hosted VM, upload the ERP exports over SFTP to a private directory, then run the import commands on the VM against the same reporting database the server opens. The scripts below use `.local/history.sqlite`; run schema migrations separately during deployment. `data_exports/` is ignored by Git; supply your own files for the examples below.

### Update invoice data

Substitute the path to your new data-only invoice export and the last date you can confirm invoice data is complete through:

```sh
./scripts/import-invoices.sh --complete-through YYYY-MM-DD "/path/to/new-invoices.xlsx"
```

Review the preview for new, unchanged, or conflicting invoices and type `commit` only when ready to write. If the export spans several workbooks, pass them together after the coverage option. Overlapping exports are fine when they include the complete set of lines for each invoice: unchanged invoices are skipped, and conflicting invoices block the batch.

Every commit requires one coverage choice. Use `--complete-through` only when you can confirm the database covers the entire day. For a backfill or partial export that doesn’t establish coverage, replace `--complete-through YYYY-MM-DD` with `--no-coverage-change`. You can also replay an unchanged export to confirm coverage without adding invoices. Failed commits leave coverage unchanged, and an older date cannot move it backward.

### Refresh the Hot Sheet

Preview and commit the full Sage **Item Listing With Sales History** workbook:

```sh
./scripts/refresh-hot-sheet.sh "/path/to/IM_ItemListingWithSalesHist.xlsx"
```

The preview shows the Sage I/M date, SKU counts by product line, and additions/removals. Type `commit` to publish the validated full snapshot. An older report cannot replace a newer one. The web server reads the snapshot without write access.

Open **Hot Sheet** to download one assigned product line. Grants are `21 → 2021`, `ASC → ASC`, `BJP → BJP`, `BSC → BAS`, `GTG → GTG`, `OAT → OAT`, and `SM → SMD`. An all-sources grant includes all seven lines.

The signed-in server saves generated workbooks in `hot-sheets/` at the repository root. The folder is gitignored and private to the server account, and each filename starts with its product line. Another authorized user requesting the same line can reuse the saved workbook. The cache filename includes a fingerprint of the latest committed invoice batch and current inventory snapshot. After a successful import, the next download generates and saves the new workbook before removing that line's older copy, even if the date in the download filename stayed the same. Local preview does not save workbooks.

You can delete the cached `.xlsx` files at any time to reclaim space. The server rebuilds missing files on demand. Clear the cache when manually replacing or editing the reporting database outside the import commands.

The Hot Sheet shows one shared date when the inventory snapshot and confirmed invoice coverage agree, and both dates when they differ. MTO uses complete months from January 2021 through the earlier date. Before an invoice import confirms coverage, the Hot Sheet labels its assumption that invoices are current through the inventory snapshot date. MTO uses shipped units from `IN` invoices across the warehouse, including kit components; credit memos, debit memos, and adjustments do not supply shipment demand. **Proposed PO Units** is an Excel what-if input.

### Import salesperson names

Use the ERP's `Salesperson No.,Name` CSV with an existing migrated private database. This works before or after importing invoices:

```sh
go run ./cmd/import-salespeople -database .local/history.sqlite data_exports/salespersons.csv
go run ./cmd/import-salespeople -database .local/history.sqlite -commit data_exports/salespersons.csv
```

The first command is a read-only preview. Review new codes, placeholders that would get names, name changes, and how many stored document groups would still show only a code. The second command previews again and asks you to type `commit` before applying changes in one transaction.

Codes are matched as text, preserving case and leading zeros. The import rejects duplicate codes and malformed rows. It adds new codes with nonblank names and updates existing names. Blank names and codes omitted from the CSV leave existing rows alone. Later invoice imports retain loaded names and use the code for any salesperson without a name. Keep the CSV private alongside the invoice exports.

### Dry-run an ERP export

Pass the data-only `.xlsx` workbooks, starting with the 2021 export. The command streams their sheets, infers the alternating label/value mapping, calculates full invoice totals, and outputs a JSON report. It creates and removes its own private SQLite staging database.

```sh
go run ./cmd/import-sales data_exports/InvoiceDeail-2021.xlsx
```

Audit one annual batch at a time. Use a workbook baseline or a migrated private database containing prior batches to check overlaps and resolve apply-to references across years.

For an overlap check, pass one or more `-baseline existing.xlsx` options before the incoming paths. The baseline is a separate set of workbooks representing already-known invoices. Without a baseline or database, all valid invoices count as new. For a reviewed incoming mapping override, use `-map ItemCode=46` (one-based value column) before the paths. The report shows the effective mapping per sheet. Invalid input or a conflicting invoice blocks the batch; the compiled command exits 1 for a blocked batch and 2 for an operational error.

Defaults are three decimal places for quantity, six for unit price, and two for `ExtensionAmt`. Change them for a standalone workbook audit with `-quantity-scale`, `-price-scale`, or `-amount-scale`; the tool rejects values it cannot represent exactly. If the system temp volume is small, use `-temp-dir` with a private directory on a volume with room for unpacked worksheet XML and SQLite staging.

The importer requires a nonblank `InvoiceType` on every row and groups documents by `InvoiceType` plus `InvoiceNo`. The ERP cannot export a permanent transaction ID, and the pair may repeat for separate transactions such as multiple adjustments. Conflicting headers block the batch; separate transactions with identical exported headers can be grouped together. `IN` and `CM` determine invoice and credit classification independently of the amount. Debit memos (`DM`) and adjustments (`AD`) contribute their signed amounts to net sales and do not reset purchase inactivity. Unknown types are counted separately and stored without reporting access. A populated bill-to snapshot replaces an entirely blank one on the same document, with every item line retained. Competing populated bill-to snapshots or conflicting line sources block the batch.

Apply-to references match typed invoices in the same A/R division and customer. A link does not imply a full reversal: both documents contribute their actual signed amounts. The `linkage` report distinguishes inherited sources, cross-source pairs, unmatched credits, references requiring review, unmapped types, and earlier stored credits newly linked by the batch.

### Commit to a private test database

Create a new private database outside the repository and apply the Goose migrations:

```sh
(
  set -eu
  umask 077
  work="$(mktemp -d)"
  touch "$work/history.sqlite"
  goose -dir db/migrations -env=none sqlite3 "$work/history.sqlite" up
  printf 'Test database: %s\n' "$work/history.sqlite"
  go run ./cmd/import-sales -database "$work/history.sqlite" -commit -no-coverage-change data_exports/InvoiceDeail-2021.xlsx
)
```

The command prints the preview and waits for the exact word `commit`. It reuses the validated staging data, acquires SQLite's write lock, and checks for conflicts again. It skips unchanged documents and atomically commits new documents, signed totals, lines, verified links, source scopes, and the audit entry. Rechecking links also lets a credit inherit a newly imported invoice's source.

The test import leaves the invoice coverage date unset. To add invoices to the database the server already uses, see [Update invoice data](#update-invoice-data).

The importer preserves the original source and stores the effective source separately. `order_sales_sources` contains the reporting scopes for each document: `''` represents **(Blank)**, and no row means the document is held for review. For verified cross-source pairs, both source codes have access to both documents. Reporting checks this relation with `EXISTS` so documents count once.

Use `-database` without `-commit` to compare read-only. A database target uses the schema's fixed 3/6/2 scales and cannot be combined with `-baseline`.

## Development checks

### Install Goose

Install the [Goose CLI](https://pressly.github.io/goose/) for tests and database migrations, then add your Go binary directory to `PATH`:

```sh
go install github.com/pressly/goose/v3/cmd/goose@v3.30.2
go_bin="$(go env GOBIN)"
export PATH="${go_bin:-$(go env GOPATH)/bin}:$PATH"
```

### Run checks

To test token validation, account enrollment, report and Hot Sheet grants, and the Hot Sheet download queue without a Cloudflare account or domain, run:

```sh
go test ./internal/web -run '^(TestCloudflareAccess|TestReportAccess|TestHotSheetAccess|TestHotSheetDownloadQueue)$' -count=1
```

To run the full checks, install `golangci-lint` and `govulncheck` if needed, then run:

```sh
go test ./...
go test -race ./...
go vet ./...
golangci-lint run ./...
govulncheck ./...
```

The reporting tests load `internal/web/testdata/seed.sql` into disposable SQLite databases. Generated sqlc code is checked in. After changing a migration or query under `db/`, regenerate it from the repository root:

```sh
go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
sqlc generate
```

SQLite stores quantities in thousandths of a unit, unit prices in millionths of a dollar, and extensions and invoice totals in USD cents. Sales use the signed extension amount (`ExtensionAmt`), including credits; the app doesn't recompute it from quantity and unit price.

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
