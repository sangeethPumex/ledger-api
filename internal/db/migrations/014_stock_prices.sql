-- Daily closing prices from Yahoo, so past days can value stocks at market instead of cost. Market data: no user column.
CREATE TABLE ledger.stock_prices (
    symbol text NOT NULL,
    day    date NOT NULL,
    close  numeric NOT NULL CHECK (close > 0),
    PRIMARY KEY (symbol, day)
);

-- "stocks": stocks at that day's close, funds and other holdings still at cost.
ALTER TABLE ledger.daily_snapshots DROP CONSTRAINT IF EXISTS daily_snapshots_valuation_check;
ALTER TABLE ledger.daily_snapshots ADD CONSTRAINT daily_snapshots_valuation_check CHECK (valuation IN ('market', 'cost', 'stocks'));
