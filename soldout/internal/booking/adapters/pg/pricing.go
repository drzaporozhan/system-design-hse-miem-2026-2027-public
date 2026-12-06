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

// ApplySectorSales блокирует секторы в порядке идентификаторов и учитывает продажи в транзакции pay.
func (q *queries) ApplySectorSales(ctx context.Context, eventID uuid.UUID, holdIDs []uuid.UUID) error {
	_, err := q.db.Exec(ctx, `/* booking.apply_sector_sales */
		WITH locked AS MATERIALIZED (
			SELECT p.sector_id, s.seats FROM sector_pricing p
			JOIN (SELECT sector_id, count(*) AS seats FROM holds WHERE id = ANY($2) GROUP BY sector_id) s
				ON s.sector_id = p.sector_id
			WHERE p.event_id = $1
			ORDER BY p.sector_id FOR UPDATE OF p
		)
		UPDATE sector_pricing p SET paid_seats = p.paid_seats + locked.seats
		FROM locked WHERE p.event_id = $1 AND p.sector_id = locked.sector_id`, eventID, holdIDs)
	if err != nil {
		return fmt.Errorf("booking/pg: учесть оплаченные места: %w", err)
	}
	return nil
}
