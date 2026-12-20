-- migrate:up
-- Add real_estate (home/property) and vehicle (cars/trucks/trailers) asset account types for accurate Net Worth.

ALTER TABLE fin.accounts DROP CONSTRAINT IF EXISTS accounts_account_type_check;
ALTER TABLE fin.accounts ADD CONSTRAINT accounts_account_type_check CHECK (
    account_type IN (
        'checking', 'savings', 'credit_card', 'investment', 'retirement',
        'mortgage', 'loan', 'cash', 'real_estate', 'vehicle', 'other'
    )
);

-- migrate:down
ALTER TABLE fin.accounts DROP CONSTRAINT IF EXISTS accounts_account_type_check;
ALTER TABLE fin.accounts ADD CONSTRAINT accounts_account_type_check CHECK (
    account_type IN (
        'checking', 'savings', 'credit_card', 'investment', 'retirement',
        'mortgage', 'loan', 'cash', 'other'
    )
);
