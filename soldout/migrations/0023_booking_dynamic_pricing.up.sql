CREATE TABLE sector_pricing (
    event_id uuid NOT NULL,
    sector_id uuid NOT NULL,
    base_price_minor bigint NOT NULL CHECK (base_price_minor > 0),
    paid_seats bigint NOT NULL DEFAULT 0 CHECK (paid_seats >= 0),
    PRIMARY KEY (event_id, sector_id)
);
COMMENT ON TABLE sector_pricing IS 'booking: базовая цена и число оплаченных мест сектора V2';

ALTER TABLE holds
    ADD COLUMN sector_id uuid,
    ADD COLUMN price_minor bigint,
    ADD CONSTRAINT holds_pricing_pair CHECK (
        (sector_id IS NULL AND price_minor IS NULL)
        OR (sector_id IS NOT NULL AND price_minor IS NOT NULL AND price_minor > 0)
    ),
    ADD CONSTRAINT holds_sector_pricing_fk FOREIGN KEY (event_id, sector_id)
        REFERENCES sector_pricing (event_id, sector_id);
CREATE INDEX holds_sector_pricing_idx ON holds (event_id, sector_id) WHERE sector_id IS NOT NULL;

ALTER TABLE orders ALTER COLUMN amount TYPE bigint USING (amount * 100)::bigint;
ALTER TABLE orders RENAME COLUMN amount TO amount_minor;
ALTER TABLE orders ADD COLUMN pricing_version smallint NOT NULL DEFAULT 1 CHECK (pricing_version IN (1, 2));
