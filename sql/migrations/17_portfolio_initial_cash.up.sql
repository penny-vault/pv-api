ALTER TABLE portfolios
    ADD COLUMN initial_cash DOUBLE PRECISION;

ALTER TABLE portfolios
    ADD CONSTRAINT portfolios_initial_cash_positive CHECK (initial_cash > 0);
