ALTER TABLE portfolios
    DROP CONSTRAINT IF EXISTS portfolios_initial_cash_positive;

ALTER TABLE portfolios
    DROP COLUMN IF EXISTS initial_cash;
