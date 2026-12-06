\set ON_ERROR_STOP on
SELECT o.event_id, oi.hold_id FROM orders o JOIN order_items oi ON oi.order_id = o.id
WHERE o.pricing_version = 2 AND o.status = 'paid'
ORDER BY o.created_at, o.id OFFSET 449 LIMIT 1 \gset

BEGIN;
\echo Блокировка секторов после первого исправления
EXPLAIN (ANALYZE, BUFFERS)
SELECT sector_id FROM sector_pricing WHERE event_id = :'event_id'
AND sector_id IN (SELECT sector_id FROM holds WHERE id = ANY(ARRAY[:'hold_id'::uuid]))
ORDER BY sector_id FOR UPDATE;
\echo Обновление счётчиков после первого исправления
EXPLAIN (ANALYZE, BUFFERS)
UPDATE sector_pricing p SET paid_seats = p.paid_seats + s.seats
FROM (SELECT sector_id, count(*) AS seats FROM holds WHERE id = ANY(ARRAY[:'hold_id'::uuid]) GROUP BY sector_id) s
WHERE p.event_id = :'event_id' AND p.sector_id = s.sector_id;
ROLLBACK;

BEGIN;
\echo Единое обновление со строгим порядком блокировок
EXPLAIN (ANALYZE, BUFFERS)
WITH locked AS MATERIALIZED (
    SELECT p.sector_id, s.seats FROM sector_pricing p
    JOIN (SELECT sector_id, count(*) AS seats FROM holds WHERE id = ANY(ARRAY[:'hold_id'::uuid]) GROUP BY sector_id) s
        ON s.sector_id = p.sector_id
    WHERE p.event_id = :'event_id'
    ORDER BY p.sector_id FOR UPDATE OF p
)
UPDATE sector_pricing p SET paid_seats = p.paid_seats + locked.seats
FROM locked WHERE p.event_id = :'event_id' AND p.sector_id = locked.sector_id;
ROLLBACK;
