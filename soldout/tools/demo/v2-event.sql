-- Отдельное мероприятие V2 на первой арене стандартного seed.
-- Повторное применение оставляет текущие цены и продажи этого мероприятия.
WITH new_event AS (
    INSERT INTO events (id, name, venue_id, starts_at, sales_open_at, sales_state)
    SELECT '10000000-0000-4000-8000-000000000004', 'Стадион V2', venue_id,
           now() + interval '30 days', now(), 'open'
    FROM events WHERE id = '10000000-0000-4000-8000-000000000001'
    ON CONFLICT (id) DO NOTHING
    RETURNING id, venue_id
)
INSERT INTO sector_pricing (event_id, sector_id, base_price_minor)
SELECT e.id, s.id, 200000 FROM new_event e JOIN sectors s ON s.venue_id = e.venue_id;
