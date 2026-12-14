\set ON_ERROR_STOP on
SELECT o.id AS order_id FROM orders o WHERE o.pricing_version = 2 AND o.status = 'paid'
ORDER BY o.created_at, o.id OFFSET 449 LIMIT 1 \gset

BEGIN;
\echo Исходная блокировка заказа
EXPLAIN (ANALYZE, BUFFERS)
SELECT id FROM orders WHERE id = :'order_id' FOR UPDATE;
\echo Исходное чтение заказа под блокировкой
EXPLAIN (ANALYZE, BUFFERS)
SELECT o.id, o.event_id, o.user_id, o.status, o.amount_minor, o.idempotency_key, o.created_at, o.updated_at, o.pricing_version,
    coalesce(array_agg(oi.hold_id ORDER BY h.id) FILTER (WHERE oi.hold_id IS NOT NULL), '{}'),
    coalesce(array_agg(h.seat_id ORDER BY h.id) FILTER (WHERE h.seat_id IS NOT NULL), '{}')
FROM orders o LEFT JOIN order_items oi ON oi.order_id = o.id LEFT JOIN holds h ON h.id = oi.hold_id
WHERE o.id = :'order_id' GROUP BY o.id;
\echo Чтение изменяемого состояния с той же блокировкой
EXPLAIN (ANALYZE, BUFFERS)
SELECT status, updated_at FROM orders WHERE id = :'order_id' FOR UPDATE;
ROLLBACK;
