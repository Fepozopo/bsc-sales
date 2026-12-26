# BSC Sales Explorer — Working Plan

## Goal

Build a private website where users can log in and explore invoice/order data, including:

- Who ordered what and when, including invoice and item history for each customer
- Where orders ship to
- Which orders and sales totals are associated with each salesperson
- Quick lookup by customer name, customer number, or invoice number, and filters for date range, salesperson, customer, item code (SKU), and ship-to location

The primary location for reporting is the **ship-to** address. Billing address may be retained for reference, but is not the main geographic dimension.

## Source data

Use the ERP's original data-only `.xlsx` exports in `data_exports/` with Excelize. Request revised exports **one year at a time**, starting with **2021**, when the company began using its own ERP. Leave 2020 and earlier outside the initial load. Do not use a company-wide sales-source allowlist to screen the revised exports. Treat all files and sheets supplied for a year as one audit batch; retain links and recheck overlaps across years as later batches arrive. The alternating field-name/value format has no conventional header row; infer mappings from embedded labels and validate the full layout without hard-coding a pair count. Read stored decimals rather than Excel's displayed values, and keep textual IDs and ZIPs as text.

The 2020 sample has one sheet, 161,054 lines, 7,104 invoices, and 27 pairs, including `BillToCountryCode` and `ShipToCountryCode`. It has no stable invoice-line ID. The 2020 run accepted 264 invoices with blank sales source; those same invoices also had both country fields blank. In the nonblank country fields, the ERP emits three-letter codes; normalize `USA` to `US` for mapping.

The 2017–2026 audit found 2,460,733 lines grouped under 110,229 distinct invoice numbers and no customer number observed in multiple divisions. Quantities were whole, unit prices used up to six decimal places, and extensions used up to two. The SQLite schema uses scales 3/6/2 for quantity, unit price, and extension. Many U.S. ship-to ZIP+4 values contain nine digits without a hyphen; the map accepts either form. See [Completed validation](#completed-validation) for geographic match rates against the bundled ZIP reference.

### Findings from the existing exports

- After adopting six-place unit prices, the full 2017–2026 dry run found 839 rows with conflicting invoice fields and no remaining precision errors. Three invoice numbers appear in more than one annual export with different customers and invoice dates. The prior ERP migration may explain the collisions; the export does not establish ownership.
- A diagnostic filter using only `21`, `ASC`, `BJP`, `BSC`, `GTG`, `MUR`, `OAT`, and `SM` removed all three cross-year collisions, retained 107,972 distinct invoice numbers, and excluded 2,525 lines (2,272 blank, 253 other codes). Those codes were used only to test the existing exports.
- After that filter, 36 invoice numbers still had differing bill-to fields. In 34 cases the bill-to groups had identical item lines and amounts; in two cases one group contained exact additional copies. Repeated lines alone do not prove an export duplicate. There were also 16 excluded blank-source lines sharing invoice number, date, division, and customer with retained lines. None was an exact item-line duplicate, and dropping them changed all 16 totals.
- The ERP review of invoice `0619643` identified an original invoice and two adjustments. The old export showed $228 plus two $228 sets and a separate −$456 credit, without showing the explicit apply-to link or the payment. A strict source filter would report $684 by dropping the credit; deduplicating the repeated positives while keeping the credit would also be wrong.

The clean 2020–2021 subset loaded into a disposable private database: 22,891 invoices and 530,889 lines, with no foreign-key violations or invoice-total mismatches. Locally it took 72 seconds, produced a 48 MiB database, and peaked at about 850 MiB of combined disk use. Median SQLite query times were 8 ms for an exact invoice, 23 ms for a commonly used SKU, and 47 ms to fetch all invoice rows for map aggregation; these are database timings, not full page-load timings.

### Revised export fields and checks

- The ERP cannot export a permanent transaction ID. Check whether other available export fields can distinguish separate transactions that share an invoice type and number, including multiple adjustments. Use the sales order number and apply-to reference as supporting evidence. One sales order can produce multiple invoices. Keep payments out of sales totals; they settle balances.
- Keep the historical ship-to and bill-to countries. Ship-to country drives the map; bill-to country is for reference. Validate against known domestic and international destinations and, where possible, an invoice for a customer whose address changed. If ship-to country is missing, a U.S. postal reference matching ZIP, state, and city can be evaluated as a separate enrichment. Leave ambiguous records off the map.
- The revised 2021–Dec. 23, 2026 workbooks contain `SalesOrderNo`, `ApplyToInvoiceNo`, and `InvoiceType`. Of 6,083 credit memos, 1,178 have an apply-to number and 1,176 resolve to one invoice in the same A/R division and customer, including 33 cross-year links. In 2021, 243 of 245 populated references resolve. The current importer groups by `InvoiceType` plus `InvoiceNo`; the pair may repeat for separate transactions. Matching exported headers can hide such a collision.
- All 36 mixed bill-to cases in the revised exports have one entirely blank bill-to snapshot and one populated snapshot, including the five targeted by credit memos. For a verified invoice, use the sole populated snapshot and retain all lines and signed amounts. Send conflicting populated snapshots to review.
- The 2026 export explicitly links blank-source credit `0001963` (−$456) to Postage Express invoice `0619643` ($684 in positive lines, $228 net), and blank-source credit `0001962` (−$661.20) to Ace Hardware invoice `0619644` ($1,044 in positive lines, $382.80 net in the export). Both invoices are `OAT`. The $34.80 difference between Ace's credit and its $696 in additional positive lines remains unreconciled. A verified link does not require a full reversal; retain both signed amounts.
- Postage Express `0619643` (June 19, 2026) is a known invoice with two adjustments in the ERP. The revised worksheet shows 57 lines (rows 106084–106140), all as `IN` with blank sales order and apply-to fields. Each of 19 item/quantity/price/amount combinations occurs three times. The 19 populated bill-to rows do not form a separate 19-line block, and the export supplies no field identifying which lines belong to which transaction. Preserve the 57 lines as one export group and keep the separately typed credit; this group cannot be presented as three distinct ERP transactions.
- Four L.L. Bean credits list source `21` and explicitly apply to `BSC` invoices for the same customer and A/R division. Each credit reverses the invoice's full $5,305.60. Under the cross-source credit rule, either source can see both documents in each verified pair.

**Amounts are USD only.** Validate the revised exports against the audited storage scales and sum the signed `ExtensionAmt` values exactly.

For revised exports, classify by `InvoiceType` and preserve signed `ExtensionAmt` for financial totals. `IN` identifies invoices, `CM` credit memos, `DM` debit memos, and `AD` adjustments. Debit memos and adjustments contribute signed amounts to net sales and do not reset purchase inactivity. The old invoice-only dry run uses a sign fallback for the earlier format. The 2020 workbook has `SalespersonNo`, but no salesperson-name field. A separate number-to-name lookup can supply names without re-exporting invoices; fall back to displaying the number when no name is available.

## Application and database

- Implement the backend in Go and start with **SQLite** on a single server with persistent local storage. The Go app serves all users and opens the database locally, avoiding a separate database hosting bill. Keep the database outside the public web directory and do not share the file across servers. Build for SQLite only; reconsider the database if multi-server deployment or measured write contention warrants it.
- Keep dependencies minimal: prefer the Go standard library and `golang.org/x` packages. Use Go's `database/sql` with **`modernc.org/sqlite`**, a SQLite driver that does not require cgo. Use **Goose** with its SQLite dialect to version and apply schema changes. Use **sqlc** with its SQLite engine to generate typed Go code from reviewed SQL queries, reading the schema from the Goose migrations instead of maintaining a second schema file. Run sqlc at build time and Goose as a migration/deployment tool; neither tool needs to be linked into the web server.
- Enable SQLite write-ahead logging (WAL) so reports can continue reading during an import, and enable foreign-key enforcement on every database connection. Use SQLite-aware backups that produce a consistent snapshot of a live database; keep protected copies off-server and test a restore before launch.
- Use server-rendered HTML with Go's `html/template`, enhanced with small static JavaScript files. No frontend framework or Wasm is planned.
- Use Google OAuth and OpenID Connect for login. The Go app uses `go-oidc` to validate Google's identity tokens. The Google Cloud app can support accounts outside the company's Workspace organization; each account must still be approved locally.
- Users request access out of band. For the initial pilot, operators use a command-line tool to approve or revoke users and manage sales-source assignments. Add an account management page when more operators need access or managing accounts on the hosted server becomes inconvenient. Bind each approval to the verified Google subject. For email addresses Google does not host, an operator must confirm that subject through a trusted work channel before linking it.
- Before a network deployment, configure HTTPS, secure session cookies, and appropriate rate limiting. The current sign-in server is loopback-only.
- Require authentication and enforce access checks on the server. Serve the site over HTTPS and avoid exposing customer addresses in public pages or logs.
- Home starts with one quick-search field for partial customer names and exact customer or invoice numbers, plus shortcuts to Invoices, Inactive customers, and the U.S. sales map. The invoice explorer shows date, invoice number, customer, salesperson, ship-to city/state, and invoice total, with 50 invoices per page. Provide a way to clear search and filters and a helpful empty state when nothing matches. Selecting an invoice shows its item lines and ship-to details. Link the customer from both views to the customer page.
- Give each customer a page keyed by customer number, not by name. Use the bill-to name for display and customer search. Different ship-to names and locations can belong to the same customer and must not split their history. Show the latest invoice date and let users browse the full invoice history newest first. Include an item history with invoice date, item code and description, quantity shipped, and a link to the invoice so users don't have to open each invoice to see what the customer bought. Use the label **Latest invoice** rather than implying the export has an order date.
- On the customer page, use a partial **Ship-to address** search with no address picker. A blank search shows all addresses; existing exact-address links still work. Show the active search or address, and apply ship-to and inclusive date filters to both histories, the latest invoice date, and total sales. Invoice and item histories paginate independently at 50 rows each; summaries cover all matching rows.
- Provide a salesperson view with invoice lists and sales totals over a selected date range. Link salesperson names from the invoice list and detail. In the invoice explorer, match any part of the salesperson name or number, ignoring case. Match complete item codes regardless of case. These filters combine with customer search, dates, and sales sources. Sales are the sum of the exported `ExtensionAmt` values, including their signs. When the item filter is active, sum only the matching lines: if a $100 invoice has $30 of the selected item, it contributes $30 in matching item sales. Label matching item sales separately from the full invoice total shown on the detail view. There is no invoicing-system report to reconcile against; verify the calculations against hand-checked XLSX fixtures.
- The **Inactive customers** report shows 50 customers per page and defaults to a cutoff one year ago, with an option to choose another date. Base inactivity on the customer's **Latest purchase invoice**. Credits, debit memos, and adjustments still appear in invoice histories and contribute their signed amounts to net sales without resetting inactivity. A later purchase after the cutoff removes the customer from the report.
- The server-rendered SVG U.S. map starts with states shaded by mapped invoice count. Selecting a state shows ZIP circles sized by invoice count and a ZIP list paginated at 50 rows. Selecting a ZIP shows matching invoices and customer links, 50 invoices per page. Totals cover all matches at each level. Preserve salesperson, date, and sales-source filters when navigating. Use the first five digits of ZIP+4, and require an explicit U.S. ship-to country and a matching ZIP/state. Keep non-U.S. and unusable locations in the national totals and off-map count; exclude them from state and ZIP totals.
- The planned **Sales Trends** report compares net sales across two calendar years using server-rendered SVG and a table of exact values. See [Where to pick up](#where-to-pick-up) for the report design.

## Initial database shape

### `orders`

One record per distinguishable ERP sales document, with a generated primary key. Before production imports, establish how to review transactions that share the export's grouping fields. Suggested fields:

- `order_id` — generated primary key
- `invoice_no` — displayed ERP invoice number, stored as text; do not assume it is unique across distinct ERP documents
- Exported document identifiers, ERP document type, sales order number, and apply-to reference or resolved link when available
- `division_no`
- `invoice_date`
- Reporting classification from the verified ERP document type in revised exports
- Full invoice total — sum of signed `ExtensionAmt` values as a scaled integer, calculated during import and stored atomically with its lines
- `customer_no` — from `CustomerNo`; store as text and verify whether it identifies a customer across divisions before importing real data
- `bill_to_name` — from `BillToName`; use for customer display and search, not as a customer identifier
- `salesperson_no` — from `SalespersonNo`; store as text
- Original `UDF_SALE_SOURCE` and a stored **effective sales source**, with the evidence for any assignment (such as the resolved apply-to link). Preserve original source values on the input or line records when they differ. Store additional viewing permissions for the documents in a verified cross-source pair separately from their effective sources.
- Ship-to name/address/city/state/ZIP/country (country may be unknown for historical data)
- Bill-to country and optional additional bill-to fields for reference

Store the ship-to snapshot on the invoice so historical destinations remain accurate if a customer's address changes.

### `order_lines`

One record per invoice item line, linked to `orders`:

- `line_id` — generated primary key; the invoice number is not a line identifier
- `order_id` — foreign key
- `item_code` — from `ItemCode`; store as text and use as the SKU filter
- `item_description` — from `ItemCodeDesc`
- `quantity_shipped`
- `unit_price`
- `extension_amount`

Use text for identifiers such as invoice, customer, and ZIP codes to preserve leading zeros. Store quantities and money as scaled SQLite `INTEGER` values, not floating point. Choose the scale for each field after auditing the export's precision, including fractional quantities and unit prices, rather than assuming everything fits in cents. Validate that values and report sums fit in signed 64-bit integers at those scales.

### `import_batches`

Record each import job's administrator, source filename or filenames, field mapping, start/completion time, status, and validation and commit results for audit and troubleshooting. This is not the duplicate-prevention mechanism by itself.

### Access scope by sales source

- **Account assignment:** Store an explicit all-sources grant or a set of selected sources for each approved account. No assigned sources and no all-sources grant means no sales records are visible.
- **Report filter:** An empty filter shows every source the account can access. Selecting one or more sources narrows that set and never grants access. Offer **(Blank)** only when the account can access verified company records that cannot be assigned to a named source.
- Store the allow-list as a relation such as `user_sales_sources(user_id, sales_source_id)`; normalize the source codes in a `sales_sources` table if useful.
- Resolve and store one effective sales source at import time. When a blank-source credit or adjustment has an authoritative link to exactly one verified invoice in the same customer and A/R division, inherit that invoice's effective source. A credit can predate its invoice; date order alone is not a conflict. For example, an `OAT` user can see the related credit and its effect on net sales without **(Blank)** access.
- When a verified credit's populated source differs from its verified linked invoice's named source, preserve both sources and allow a user with either source to see both documents and their effect on net sales. Sharing applies only to that directly verified invoice–credit pair, and does not extend through other links or grant general access to the other source. Count each document once even when a user has access through both sources.
- Enforce this scope in SQL using the same indexed source permissions for invoice details and lists, customer pages, inactivity, totals, maps, and any later exports or charts. Apply ship-to searches, latest invoice and purchase dates, and both customer histories only to visible documents. A verified company credit with a blank source and no resolvable invoice is visible in **(Blank)** while awaiting a link. Recheck it as additional data arrives and move it to the named source once verified. Ambiguous links and unverified ownership remain restricted to import review.

## Historical load and recurring imports

Recurring exports can contain overlapping dates, and a credit can arrive in a different workbook or year than the original invoice. Audit each revised annual batch for complete documents and check overlaps using available export fields. Corrections to previously imported invoice content are not applied automatically. Track pending references across batches and resolve them through the same audited import process when supporting records arrive.

**Current:** Use `cmd/import-sales` to preview and commit Excel imports from the command line. **Planned:** Give authorized import administrators the following workflow in the website. Keep import administration separate from access administration and reporting permissions.

1. **Create and map.** An authorized import administrator attaches the XLSX workbook or workbooks to an import job in the website. Import jobs and previews are not available through ordinary reporting access. Prefill the mapping from the embedded labels and let the administrator review or override the source value-column positions on the job. Support the pair-based format only.
2. **Dry run.** Validate the full input without changing live invoice data. Check shared fields and the full collection of lines in each provisional document group. Ignore row order but preserve repeated identical lines unless the ERP proves they are duplicate export records. Resolve apply-to links against both the incoming batch and SQLite. Report new, unchanged, conflicting, pending, and excluded records separately, including how blank sources would be assigned. Keep ambiguous links, mixed line sources, and uncertain ownership in review rather than dropping lines or guessing. Keep the existing reject-on-conflict rule until the revised rules are validated.
3. **Commit.** After a successful dry run, an administrator explicitly commits the same validated input and mapping. Changes to the file or mapping require a new dry run. Run only one import commit at a time and keep file parsing and validation outside the write transaction. In that transaction, recheck links and conflicts, skip unchanged documents, and atomically store new documents, lines, totals, and effective sources. Keep unresolved references available for rechecking whether the document is visible under **(Blank)** or restricted to review. If a conflict or error blocks the commit, roll back and record the outcome.

Before sizing the production server, load the full history into a test SQLite database. Measure the database size, peak disk usage during import (including staging and WAL files), and response times for invoice search, item-filtered totals, and the U.S. map. Use those measurements, plus backup space and growth headroom, to choose the hosting plan.

## Current decisions and remaining questions

- Initial reporting scope: order explorer, customer and salesperson histories, inactive customers report, and U.S. sales map with state and ZIP drill-down. **Sales Trends** is the next reporting addition. Exports remain out of scope.
- **Implemented:** `cmd/server` serves reports from an existing private SQLite database opened read-only on loopback. `internal/web` owns report handlers, templates, styles, and the map assets. Synthetic data lives only in the reporting tests. The `import-sales` command previews or commits Excel imports through `internal/importer`.
- Access: Google sign-in and CLI approvals gate the local site. `manage-access` lists approved accounts and replaces their sales-source grants. Accounts with no grant can sign in but see no sales data.
- First administrator for website import management: configure a known approved identity through protected deployment configuration.
- Still undecided: hosting provider and server size, backup schedule and retention, deployment/migration procedure, and the production state-boundary edition.

## Where to pick up

1. **Add a Sales Trends report.** Add a report link alongside the existing reports. Use two year dropdowns and the existing sales-source filter. Keep selections in the URL so the same comparison can be revisited.

   - **Year selection.** Offer years with imported sales documents visible to the account. Default to the current calendar year versus the previous year when both are available. On January 1, default to the two most recent available completed years. If a default year is unavailable, use the most recent available pair. When the first year changes, default the comparison to its preceding year if available; users can still choose any two distinct available years. If fewer than two years are available, explain that there is not enough history to compare.
   - **Comparison periods.** When either selected year is the current year, label the comparison **Year to date** and include documents through yesterday in the reporting timezone. Apply the same month and day to the other year; use February 28 if the cutoff is February 29 and that year has no leap day. Show the cutoff for each series and label any incomplete month **Partial**. If the current year is explicitly selected on January 1, explain that it has no elapsed days. When both years are historical, compare January through December in both years regardless of today's date.
   - **Presentation.** Show each period's net sales, the dollar change from the comparison year, and the percentage change when the comparison total is positive. Use side-by-side bars for the same month in each year and a table with exact monthly values and differences. Plot negative net sales below zero. Show zero for months within the comparison period with no matching documents, and leave months beyond the cutoff blank.
   - **Data and access.** Add a sqlc aggregate query in `db/queries.sql` that uses the existing invoice-date index to read only the two selected ranges, even when the years are not consecutive. Group by invoice year and month, and sum stored signed invoice totals in USD cents. Apply the same sales-source permissions and filter to both periods using `EXISTS`, so documents visible through multiple sources count once and credits, debit memos, and adjustments retain their signed amounts. Derive the summary and both monthly series from the same result of at most 24 rows. Use Go templates and server-rendered SVG; no charting library, schema migration, or cache is needed for the first version.
   - **Verification.** Use fixtures to check totals against the invoice report for the same date ranges and source filters. Cover January 1 defaults, leap-day cutoffs, partial months, nonconsecutive years, months with no sales, and signed totals. Verify that changing URL parameters cannot expose out-of-scope data and overlapping source grants do not double-count documents. Measure the finished page with full history; the prototype SQLite query took about 21 ms for all reportable sources across roughly 37,000 documents from 2025–2026. That was query time only.

2. **Size and deploy a private pilot.** Measure full-history report loads and peak import disk use before choosing the host. Configure HTTPS, secure session cookies, and a separate Google OAuth client for the hosted app. Back up the reporting and access databases off-host and test restoring both. Assign the intended sales-source grants before inviting a small group. Measure map interactions on the pilot's actual connection and use feedback to decide whether the map or search needs more work.
3. **Add an access administration page when operators need it.** Let designated access admins list approved accounts, approve or revoke access, and assign sales sources through the app. Enforce the admin role on the server, independently of report permissions and import administration. Grant and revoke the access-admin role through the CLI; the web page cannot promote users. Record who changed whose access, what changed, and when. Revoking app access must invalidate active sessions, and removing the admin role must block further admin actions even in an existing session. Keep the CLI available for operator recovery if an admin gets locked out.

## Completed validation

- **2020 workbook audit and dry run.** See the source notes above and the README command. Synthetic fixtures cover overlap, repeated identical lines, conflicting headers and amounts, and invalid workbooks. No reporting database is used for those fixtures.
- **Six revised annual exports.** Loaded 2021 through Dec. 23, 2026 in order into a fresh SQLite database. All 101,890 document groups and 2,298,384 lines matched the workbook audit by group line count and signed total. SQLite integrity and foreign-key checks passed. Verified all 1,176 credit links (33 cross-year), 1,172 inherited sources, four cross-source pairs, and 509 credits under **(Blank)**. Two populated apply-to references remain unresolved because their invoices are absent. Imports took 54–62 seconds per year on the verification Mac; the database is about 217 MiB.
- **ZIP reference.** [`reference/geography/zcta.csv`](reference/geography/zcta.csv) is byte-identical to the published [DataHub US ZIP Code Areas CSV](https://datahub.io/core/us-zip-codes), version `2026.0.0`, marked U.S. public domain. Its 33,791 approximate area points come from the 2026 Census Gazetteer; state assignments use the 2020 ZCTA-to-county relationship file. The app bundles the 33,642 projected points for the 50 states and DC. Of the 98,069 document groups with an explicit U.S. ship-to country, a supported state, and a correctly formatted ZIP, 97,637 match on state and ZIP5 (6,039 of 6,081 distinct pairs). For the other 432 groups, 407 have no ZCTA entry and 25 have a different state in the CSV. Another 2,004 groups have no ship-to country. Use the [DataHub download URL](https://datahub.io/core/us-zip-codes/_r/-/data/zcta.csv) for deliberate refreshes.
- **Local reports with the private full history.** The national list and map matched the stored signed total and all 101,890 reportable document groups. Lowercase SKU search and multiple-source totals also matched SQLite. Thirteen invoice numbers are shared by more than one reportable ERP document; report links now include the type whenever available. The verification database was unchanged.
- **Local Google sign-in.** Sign-in worked with the real Google OAuth client before per-account grants were added. The operator CLI can approve and revoke users; report permissions are verified in automated tests using disposable databases.
- **Sales-source permissions.** Server-side report queries enforce each account's current grant and any narrower source filter. Automated tests verify different grants for two approved accounts, unapproved sign-in, direct URLs, out-of-scope filters, linked credits, and grant changes during an active session. Local manual testing found no issues.
