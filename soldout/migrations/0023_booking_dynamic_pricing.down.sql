ALTER TABLE orders DROP COLUMN pricing_version;
ALTER TABLE orders RENAME COLUMN amount_minor TO amount;
ALTER TABLE orders ALTER COLUMN amount TYPE numeric(21, 2) USING amount::numeric / 100;

DROP INDEX holds_sector_pricing_idx;
ALTER TABLE holds DROP CONSTRAINT holds_sector_pricing_fk, DROP CONSTRAINT holds_pricing_pair,
    DROP COLUMN sector_id, DROP COLUMN price_minor;
DROP TABLE sector_pricing;
