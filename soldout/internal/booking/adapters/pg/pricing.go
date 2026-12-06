package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// HoldPrice берёт общую блокировку сектора до коммита hold.
func (q *queries) HoldPrice(ctx context.Context, eventID, sectorID uuid.UUID) (int64, int64, bool, error) {
	var base, sold int64
	err := q.db.QueryRow(ctx, `/* booking.hold_price */
		SELECT base_price_minor, paid_seats FROM sector_pricing
		WHERE event_id = $1 AND sector_id = $2 FOR SHARE`, eventID, sectorID).Scan(&base, &sold)
	if err == nil {
		return base, sold, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, false, fmt.Errorf("booking/pg: прочитать цену сектора: %w", err)
	}
	var enabled bool
	if err := q.db.QueryRow(ctx, `/* booking.pricing_enabled */
		SELECT EXISTS (SELECT 1 FROM sector_pricing WHERE event_id = $1)`, eventID).Scan(&enabled); err != nil {
		return 0, 0, false, fmt.Errorf("booking/pg: проверить режим цены: %w", err)
	}
	if enabled {
		return 0, 0, false, fmt.Errorf("booking/pg: для сектора %s мероприятия %s не настроена цена", sectorID, eventID)
	}
	return 0, 0, false, nil
}

// LockOrderSectors захватывает строки секторов в общем порядке до блокировки hold.
func (q *queries) LockOrderSectors(ctx context.Context, eventID uuid.UUID, holdIDs []uuid.UUID) error {
	_, err := q.db.Exec(ctx, `/* booking.lock_order_sectors */
		SELECT sector_id FROM sector_pricing WHERE event_id = $1
		AND sector_id IN (SELECT sector_id FROM holds WHERE id = ANY($2)) ORDER BY sector_id FOR UPDATE`, eventID, holdIDs)
	if err != nil {
		return fmt.Errorf("booking/pg: заблокировать секторы заказа: %w", err)
	}
	return nil
}

// CountPaidSeats учитывает позиции только в транзакции первого перехода заказа в paid.
func (q *queries) CountPaidSeats(ctx context.Context, eventID uuid.UUID, holdIDs []uuid.UUID) error {
	_, err := q.db.Exec(ctx, `/* booking.count_paid_seats */
		UPDATE sector_pricing p SET paid_seats = p.paid_seats + s.seats
		FROM (SELECT sector_id, count(*) AS seats FROM holds WHERE id = ANY($2) GROUP BY sector_id) s
		WHERE p.event_id = $1 AND p.sector_id = s.sector_id`, eventID, holdIDs)
	if err != nil {
		return fmt.Errorf("booking/pg: учесть оплаченные места: %w", err)
	}
	return nil
}
