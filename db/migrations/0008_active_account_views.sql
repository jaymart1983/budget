-- migrate:up
-- Ensure readonly analytical views automatically exclude hidden/archived accounts (is_active = FALSE).

CREATE OR REPLACE VIEW fin.v_transactions_enriched AS
SELECT
    t.id,
    t.posted_date,
    t.transacted_date,
    t.amount,
    t.merchant_name,
    t.description,
    t.is_pending,
    t.is_transfer,
    t.notes,
    t.tags,
    t.source,
    a.id AS account_id,
    a.code AS account_code,
    a.name AS account_name,
    a.account_type,
    c.id AS category_id,
    COALESCE(c.name, 'Uncategorized') AS category_name,
    COALESCE(c.group_name, 'Other') AS category_group,
    COALESCE(c.kind, 'expense') AS category_kind,
    EXISTS (SELECT 1 FROM fin.receipts r WHERE r.matched_transaction_id = t.id) AS has_receipt
FROM fin.transactions t
JOIN fin.accounts a ON a.id = t.account_id
LEFT JOIN fin.categories c ON c.id = t.category_id
WHERE a.is_active = TRUE;

CREATE OR REPLACE VIEW fin.v_monthly_spending AS
SELECT
    date_trunc('month', t.posted_date)::date AS month,
    COALESCE(c.name, 'Uncategorized') AS category_name,
    COALESCE(c.group_name, 'Other') AS category_group,
    COALESCE(c.kind, 'expense') AS category_kind,
    COUNT(*) AS tx_count,
    SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END) AS spent_amount,
    SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END) AS inflow_amount,
    SUM(t.amount) AS net_amount
FROM fin.transactions t
JOIN fin.accounts a ON a.id = t.account_id
LEFT JOIN fin.categories c ON c.id = t.category_id
WHERE a.is_active = TRUE AND t.is_transfer = FALSE
GROUP BY 1, 2, 3, 4;

ALTER VIEW fin.v_transactions_enriched OWNER TO budget_owner;
ALTER VIEW fin.v_monthly_spending OWNER TO budget_owner;

GRANT SELECT ON fin.v_transactions_enriched, fin.v_monthly_spending
    TO budget_app, budget_worker, budget_readonly;

-- migrate:down
CREATE OR REPLACE VIEW fin.v_transactions_enriched AS
SELECT
    t.id,
    t.posted_date,
    t.transacted_date,
    t.amount,
    t.merchant_name,
    t.description,
    t.is_pending,
    t.is_transfer,
    t.notes,
    t.tags,
    t.source,
    a.id AS account_id,
    a.code AS account_code,
    a.name AS account_name,
    a.account_type,
    c.id AS category_id,
    COALESCE(c.name, 'Uncategorized') AS category_name,
    COALESCE(c.group_name, 'Other') AS category_group,
    COALESCE(c.kind, 'expense') AS category_kind,
    EXISTS (SELECT 1 FROM fin.receipts r WHERE r.matched_transaction_id = t.id) AS has_receipt
FROM fin.transactions t
JOIN fin.accounts a ON a.id = t.account_id
LEFT JOIN fin.categories c ON c.id = t.category_id;

CREATE OR REPLACE VIEW fin.v_monthly_spending AS
SELECT
    date_trunc('month', t.posted_date)::date AS month,
    COALESCE(c.name, 'Uncategorized') AS category_name,
    COALESCE(c.group_name, 'Other') AS category_group,
    COALESCE(c.kind, 'expense') AS category_kind,
    COUNT(*) AS tx_count,
    SUM(CASE WHEN t.amount < 0 THEN ABS(t.amount) ELSE 0 END) AS spent_amount,
    SUM(CASE WHEN t.amount > 0 THEN t.amount ELSE 0 END) AS inflow_amount,
    SUM(t.amount) AS net_amount
FROM fin.transactions t
LEFT JOIN fin.categories c ON c.id = t.category_id
WHERE t.is_transfer = FALSE
GROUP BY 1, 2, 3, 4;

ALTER VIEW fin.v_transactions_enriched OWNER TO budget_owner;
ALTER VIEW fin.v_monthly_spending OWNER TO budget_owner;

GRANT SELECT ON fin.v_transactions_enriched, fin.v_monthly_spending
    TO budget_app, budget_worker, budget_readonly;
