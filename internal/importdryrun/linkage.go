package importdryrun

import (
	"context"
	"fmt"
)

// Linkage counts incoming reference outcomes and earlier credits newly linked
// by this batch. Debit memos and adjustments count toward net sales without
// counting as purchases. Unmapped types remain out of reporting.
type Linkage struct {
	LinkedCredits        int `json:"linked_credits"`
	InheritedSource      int `json:"inherited_source"`
	CrossSourcePairs     int `json:"cross_source_pairs"`
	UnlinkedCredits      int `json:"unlinked_credits"`
	BlankCredits         int `json:"credits_visible_under_blank"`
	ReviewLinks          int `json:"credits_with_conflicting_reference"`
	DebitMemos           int `json:"debit_memos"`
	Adjustments          int `json:"adjustments"`
	UnmappedTypes        int `json:"unmapped_types"`
	EarlierCreditsLinked int `json:"earlier_credits_linked"`
}

// previewLinkage reports the result against the union of workbook and prior
// documents. Both preview and commit use the same matching rules.
func previewLinkage(ctx context.Context, db targetQueryer, documents string) (*Linkage, error) {
	var revised int
	var l Linkage
	err := db.QueryRowContext(ctx, `WITH documents AS MATERIALIZED (`+documents+`), `+resolveCredits+`
		SELECT COUNT(*) FILTER (WHERE incoming AND erp_invoice_type <> ''),
		       COUNT(*) FILTER (WHERE incoming AND link_status = 'linked'),
		       COUNT(*) FILTER (WHERE incoming AND link_status = 'linked' AND sales_source = '' AND invoice_source <> ''),
		       COUNT(*) FILTER (WHERE incoming AND link_status = 'linked' AND sales_source <> ''
		                       AND invoice_source <> '' AND sales_source <> invoice_source),
		       COUNT(*) FILTER (WHERE incoming AND link_status = 'unlinked'),
		       COUNT(*) FILTER (WHERE incoming AND erp_invoice_type = 'CM' AND link_status <> 'review'
		                       AND sales_source = '' AND COALESCE(invoice_source, '') = ''),
		       COUNT(*) FILTER (WHERE incoming AND link_status = 'review'),
		       COUNT(*) FILTER (WHERE incoming AND erp_invoice_type = 'DM'),
		       COUNT(*) FILTER (WHERE incoming AND erp_invoice_type = 'AD'),
		       COUNT(*) FILTER (WHERE incoming AND erp_invoice_type NOT IN ('', 'IN', 'CM', 'DM', 'AD')),
		       COUNT(*) FILTER (WHERE NOT incoming AND NOT previously_linked AND link_status = 'linked')
		FROM resolved
	`).Scan(&revised, &l.LinkedCredits, &l.InheritedSource, &l.CrossSourcePairs, &l.UnlinkedCredits,
		&l.BlankCredits, &l.ReviewLinks, &l.DebitMemos, &l.Adjustments, &l.UnmappedTypes, &l.EarlierCreditsLinked)
	if err != nil {
		return nil, fmt.Errorf("preview credit links: %w", err)
	}
	if revised == 0 && l.EarlierCreditsLinked == 0 {
		return nil, nil
	}
	return &l, nil
}

// The projection is unique on (invoice_no, erp_invoice_type). Unchanged overlaps
// use the incoming copy so a reimport does not introduce a second candidate.
const targetDocuments = `
	WITH incoming AS MATERIALIZED (
		SELECT o.order_id, i.invoice_no, i.erp_invoice_type, i.division_no, i.customer_no,
		       i.sales_source, i.apply_to_invoice_no
		FROM incoming_orders i LEFT JOIN orders o USING (invoice_no, erp_invoice_type)
	)
	SELECT order_id, invoice_no, erp_invoice_type, division_no, customer_no,
	       sales_source, apply_to_invoice_no, 1 AS incoming, 0 AS previously_linked
	FROM incoming
	UNION ALL
	SELECT o.order_id, o.invoice_no, o.erp_invoice_type, o.division_no, o.customer_no,
	       o.sales_source, o.apply_to_invoice_no, 0, l.credit_order_id IS NOT NULL
	FROM orders o LEFT JOIN order_credit_links l ON l.credit_order_id = o.order_id
	WHERE o.order_id NOT IN (SELECT order_id FROM incoming WHERE order_id IS NOT NULL)
`

const workbookDocuments = `
	SELECT NULL AS order_id, invoice_no, erp_invoice_type, division_no, customer_no,
	       sales_source, apply_to_invoice_no, batch = 1 AS incoming, 1 AS previously_linked
	FROM staged_documents d
	WHERE batch = 1 OR NOT EXISTS (
		SELECT 1 FROM invoices i WHERE i.batch = 1 AND i.document_key = d.document_key
	)
`

// A typed invoice key is unique, and the account must agree before letting the
// link change access. A credit can legitimately predate its invoice.
const resolveCredits = `
resolved AS (
	SELECT d.*, CASE WHEN d.division_no = i.division_no AND d.customer_no = i.customer_no
	                  THEN i.order_id END AS invoice_order_id,
	       CASE WHEN d.division_no = i.division_no AND d.customer_no = i.customer_no
	            THEN i.sales_source END AS invoice_source,
	       CASE
	           WHEN d.erp_invoice_type <> 'CM' THEN ''
	           WHEN i.invoice_no IS NULL THEN 'unlinked'
	           WHEN d.division_no = i.division_no AND d.customer_no = i.customer_no THEN 'linked'
	           ELSE 'review'
	       END AS link_status
	FROM documents d
	LEFT JOIN documents i ON d.erp_invoice_type = 'CM' AND i.erp_invoice_type = 'IN'
	    AND d.apply_to_invoice_no <> '' AND i.invoice_no = d.apply_to_invoice_no
)
`

// Rebuild derived access from original sources and direct links in one write
// transaction. This rechecks earlier credits when an invoice arrives later
// and prevents a permission obtained through one link from spreading to others.
const storeLinkage = `
CREATE TEMP TABLE resolved_documents AS
WITH documents AS MATERIALIZED (
	SELECT order_id, invoice_no, erp_invoice_type, division_no, customer_no,
	       sales_source, apply_to_invoice_no
	FROM orders
), ` + resolveCredits + `
SELECT * FROM resolved;

DELETE FROM order_credit_links;
INSERT INTO order_credit_links (credit_order_id, invoice_order_id)
SELECT order_id, invoice_order_id FROM resolved_documents WHERE link_status = 'linked';

UPDATE orders AS o
SET effective_sales_source = COALESCE(NULLIF(r.sales_source, ''), r.invoice_source, '')
FROM resolved_documents r
WHERE o.order_id = r.order_id
  AND o.effective_sales_source <> COALESCE(NULLIF(r.sales_source, ''), r.invoice_source, '');

DELETE FROM order_sales_sources;
INSERT INTO order_sales_sources (order_id, sales_source)
SELECT o.order_id, o.effective_sales_source
FROM orders o JOIN resolved_documents r USING (order_id)
WHERE r.erp_invoice_type IN ('', 'IN', 'CM', 'DM', 'AD') AND r.link_status <> 'review'
UNION
SELECT r.order_id, r.invoice_source FROM resolved_documents r
WHERE r.link_status = 'linked' AND r.sales_source <> '' AND r.invoice_source <> ''
    AND r.sales_source <> r.invoice_source
UNION
SELECT r.invoice_order_id, r.sales_source FROM resolved_documents r
WHERE r.link_status = 'linked' AND r.sales_source <> '' AND r.invoice_source <> ''
    AND r.sales_source <> r.invoice_source;
`
