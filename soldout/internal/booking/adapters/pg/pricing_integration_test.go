package pg_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	bookingpg "github.com/nikolaysavelev/soldout/internal/booking/adapters/pg"
	"github.com/nikolaysavelev/soldout/internal/booking/api"
	"github.com/nikolaysavelev/soldout/internal/booking/app"
	catalogapi "github.com/nikolaysavelev/soldout/internal/catalog/api"
	"github.com/nikolaysavelev/soldout/internal/platform/db"
	"github.com/nikolaysavelev/soldout/internal/platform/outbox"
)

func TestPricingStepWithConcurrentHoldAndPay(t *testing.T) {
	ctx, pool := bookingTestDB(t)
	for _, scenario := range []struct {
		name                string
		holdFirst, rollback bool
		wantPrice           int64
	}{
		{"hold_before_commit", true, false, 200000},
		{"hold_after_commit", false, false, 220000},
		{"hold_after_rollback", false, true, 200000},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			event := uuid.New()
			venue := uuid.MustParse("20000000-0000-4000-8000-000000000001")
			sector := uuid.MustParse("30000000-0000-4000-8000-0000000003e9")
			seedPricingStep(t, ctx, pool, event, venue, sector)
			store := bookingpg.New(pool, bookingpg.WithOutbox(outbox.NewWriter(outbox.Options{})))
			service := func(store app.Store, payment api.PaymentGateway) *app.Service {
				return app.New(store, fakeCatalog{eventID: event, venueID: venue, sectorID: sector}, fakeQueue{}, payment, fakeTickets{},
					app.Options{HoldTTL: time.Minute, TicketPriceMinor: 500000}, slog.Default())
			}
			charges := make(chan api.ChargeRequest, 4)
			svc := service(store, recordingPayment{charges})
			makeHold := func(seat int64, user uuid.UUID) api.Hold {
				t.Helper()
				h, err := svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: seat, UserID: user, AdmissionToken: "ok"})
				if err != nil || h.PriceMinor == nil || *h.PriceMinor != 200000 {
					t.Fatalf("hold до перехода: %+v, %v", h, err)
				}
				return h
			}
			makeOrder := func(h api.Hold) api.Order {
				t.Helper()
				o, _, err := svc.CreateOrder(ctx, api.CreateOrderInput{HoldIDs: []uuid.UUID{h.ID}, UserID: h.UserID, IdempotencyKey: h.ID.String()})
				if err != nil || o.AmountMinor != 200000 {
					t.Fatalf("сумма заказа из старой брони: %+v, %v", o, err)
				}
				return o
			}
			order := makeOrder(makeHold(100, uuid.New()))
			oldHold := makeHold(101, uuid.New())
			pay := func(svc *app.Service, orderID uuid.UUID, key string) error {
				_, err := svc.PayOrder(ctx, api.PayOrderInput{OrderID: orderID, IdempotencyKey: key})
				return err
			}
			gate := make(chan struct{})
			defer func() {
				select {
				case <-gate:
				default:
					close(gate)
				}
			}()
			locked := make(chan struct{})
			forcedRollback := errors.New("откат после обновления счётчика")
			barrier := func() error {
				close(locked)
				select {
				case <-gate:
					if scenario.rollback {
						return forcedRollback
					}
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			blockedStore := pricingBarrierStore{Store: store, afterHoldPrice: scenario.holdFirst, barrier: barrier}
			blockedSvc := service(blockedStore, recordingPayment{charges})
			type holdResult struct {
				hold api.Hold
				err  error
			}
			holds, pays := make(chan holdResult, 1), make(chan error, 1)
			startHold := func(svc *app.Service) {
				go func() {
					h, err := svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: 102, UserID: uuid.New(), AdmissionToken: "ok"})
					holds <- holdResult{h, err}
				}()
			}
			startPay := func(svc *app.Service) { go func() { pays <- pay(svc, order.ID, "first") }() }
			if scenario.holdFirst {
				startHold(blockedSvc)
			} else {
				startPay(blockedSvc)
			}
			select {
			case <-locked:
			case <-time.After(5 * time.Second):
				t.Fatal("первая операция не дошла до барьера")
			}
			if scenario.holdFirst {
				startPay(svc)
				waitForPricingLock(t, ctx, pool, "booking.apply_sector_sales")
			} else {
				startHold(svc)
				waitForPricingLock(t, ctx, pool, "booking.hold_price")
			}
			var repeat chan error
			if !scenario.holdFirst && !scenario.rollback {
				repeat = make(chan error, 1)
				go func() { repeat <- pay(svc, order.ID, "concurrent") }()
				waitForPricingLock(t, ctx, pool, "booking.lock_order_status")
			}
			close(gate)
			h := <-holds
			if h.err != nil || h.hold.PriceMinor == nil || *h.hold.PriceMinor != scenario.wantPrice {
				t.Fatalf("конкурентная бронь: %+v, %v; ожидалась цена %d", h.hold, h.err, scenario.wantPrice)
			}
			payErr := <-pays
			wantSales, wantOutbox := 100, 1
			if scenario.rollback {
				if !errors.Is(payErr, forcedRollback) {
					t.Fatalf("ожидался откат: %v", payErr)
				}
				wantSales, wantOutbox = 99, 0
				got, err := svc.GetOrder(ctx, order.ID)
				if err != nil || got.Status != api.OrderPending {
					t.Fatalf("заказ после отката: %+v, %v", got, err)
				}
			} else if payErr != nil {
				t.Fatal(payErr)
			}
			if repeat != nil {
				if err := <-repeat; err != nil {
					t.Fatalf("конкурентный повтор pay: %v", err)
				}
			}
			assertSectorSales(t, ctx, pool, event, wantSales, wantOutbox)
			firstCharge := <-charges
			if firstCharge.AmountMinor != 200000 || firstCharge.IdempotencyKey != "v2:order:"+order.ID.String() {
				t.Fatalf("неверный запрос PSP: %+v", firstCharge)
			}
			if scenario.rollback {
				return
			}
			for _, key := range []string{"first", "different"} {
				if err := pay(svc, order.ID, key); err != nil {
					t.Fatal(err)
				}
			}
			assertSectorSales(t, ctx, pool, event, 100, 1)
			if len(charges) != 0 {
				t.Fatal("повтор оплаты обратился к PSP")
			}
			oldOrder := makeOrder(oldHold)
			if err := pay(svc, oldOrder.ID, "old-hold"); err != nil {
				t.Fatal(err)
			}
			if charge := <-charges; charge.AmountMinor != 200000 {
				t.Fatalf("старая бронь была переоценена: %+v", charge)
			}
			assertSectorSales(t, ctx, pool, event, 101, 2)
		})
	}
}

func TestConcurrentPayAcrossSectors(t *testing.T) {
	ctx, pool := bookingTestDB(t)
	event := uuid.New()
	venue := uuid.MustParse("20000000-0000-4000-8000-000000000001")
	first := uuid.MustParse("30000000-0000-4000-8000-0000000003e9")
	second := uuid.MustParse("30000000-0000-4000-8000-0000000003ea")
	if _, err := pool.Exec(ctx, `INSERT INTO events (id, name, venue_id, starts_at, sales_open_at, sales_state)
		VALUES ($1, 'Тест двух секторов V2', $2, now(), now(), 'open')`, event, venue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO sector_pricing (event_id, sector_id, base_price_minor)
		VALUES ($1, $2, 200000), ($1, $3, 100000)`, event, first, second); err != nil {
		t.Fatal(err)
	}
	catalog := twoSectorCatalog{fakeCatalog: fakeCatalog{eventID: event, venueID: venue, sectorID: first}, second: second}
	svc := app.New(bookingpg.New(pool), catalog, fakeQueue{}, fakePayment{}, fakeTickets{}, app.Options{HoldTTL: time.Minute}, slog.Default())
	var orders []uuid.UUID
	for _, seats := range [][2]int64{{1, 1001}, {1002, 2}} {
		user := uuid.New()
		var holdIDs []uuid.UUID
		for _, seat := range seats {
			hold, err := svc.CreateHold(ctx, api.CreateHoldInput{EventID: event, SeatID: seat, UserID: user, AdmissionToken: "ok"})
			if err != nil {
				t.Fatal(err)
			}
			holdIDs = append(holdIDs, hold.ID)
		}
		order, _, err := svc.CreateOrder(ctx, api.CreateOrderInput{HoldIDs: holdIDs, UserID: user, IdempotencyKey: user.String()})
		if err != nil || order.AmountMinor != 300000 {
			t.Fatalf("заказ из двух секторов: %+v, %v", order, err)
		}
		orders = append(orders, order.ID)
	}
	start := make(chan struct{})
	results := make(chan error, len(orders))
	for _, orderID := range orders {
		go func() {
			<-start
			_, err := svc.PayOrder(ctx, api.PayOrderInput{OrderID: orderID})
			results <- err
		}()
	}
	close(start)
	for range orders {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	for _, sector := range []uuid.UUID{first, second} {
		var sold int
		err := pool.QueryRow(ctx, `SELECT paid_seats FROM sector_pricing WHERE event_id = $1 AND sector_id = $2`, event, sector).Scan(&sold)
		if err != nil || sold != 2 {
			t.Fatalf("сектор %s: оплачено мест %d, ожидалось 2: %v", sector, sold, err)
		}
	}
}

type twoSectorCatalog struct {
	fakeCatalog
	second uuid.UUID
}

func (c twoSectorCatalog) GetSeat(ctx context.Context, id int64) (catalogapi.Seat, error) {
	seat, err := c.fakeCatalog.GetSeat(ctx, id)
	if id > 1000 {
		seat.SectorID = c.second
	}
	return seat, err
}

type recordingPayment struct{ charges chan api.ChargeRequest }

func (p recordingPayment) Charge(ctx context.Context, req api.ChargeRequest) (api.ChargeResult, error) {
	p.charges <- req
	return (fakePayment{}).Charge(ctx, req)
}

type pricingBarrierStore struct {
	app.Store
	afterHoldPrice bool
	barrier        func() error
}

func (s pricingBarrierStore) InTx(ctx context.Context, fn func(app.Tx) error) error {
	return s.Store.InTx(ctx, func(tx app.Tx) error {
		return fn(pricingBarrierTx{Tx: tx, afterHoldPrice: s.afterHoldPrice, barrier: s.barrier})
	})
}

type pricingBarrierTx struct {
	app.Tx
	afterHoldPrice bool
	barrier        func() error
}

func (tx pricingBarrierTx) HoldPrice(ctx context.Context, eventID, sectorID uuid.UUID) (int64, int64, bool, error) {
	base, sold, enabled, err := tx.Tx.HoldPrice(ctx, eventID, sectorID)
	if err == nil && tx.afterHoldPrice {
		err = tx.barrier()
	}
	return base, sold, enabled, err
}

func (tx pricingBarrierTx) AppendOutbox(ctx context.Context, event api.OrderPaidEvent) error {
	if err := tx.Tx.AppendOutbox(ctx, event); err != nil {
		return err
	}
	if !tx.afterHoldPrice {
		return tx.barrier()
	}
	return nil
}

func waitForPricingLock(t *testing.T, ctx context.Context, pool *db.Pool, query string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		var waiting bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE $1)`, "%/* "+query+" */%").Scan(&waiting)
		if err != nil {
			t.Fatalf("операция %s не дождалась блокировки: %v", query, err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func seedPricingStep(t *testing.T, ctx context.Context, pool *db.Pool, event, venue, sector uuid.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO events (id, name, venue_id, starts_at, sales_open_at, sales_state)
		VALUES ($1, 'Тест V2', $2, now(), now(), 'open')`, event, venue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO sector_pricing (event_id, sector_id, base_price_minor, paid_seats)
		VALUES ($1, $2, 200000, 99)`, event, sector); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `WITH seeded_holds AS (
		INSERT INTO holds (id, event_id, seat_id, user_id, status, expires_at, sector_id, price_minor)
		SELECT gen_random_uuid(), $1, n, gen_random_uuid(), 'confirmed', now(), $2, 200000
		FROM generate_series(1, 99) n RETURNING id, user_id
	), seeded_orders AS (
		INSERT INTO orders (id, event_id, user_id, status, amount_minor, idempotency_key, pricing_version)
		SELECT id, $1, user_id, 'paid', 200000, id::text, 2 FROM seeded_holds RETURNING id
	)
	INSERT INTO order_items (order_id, hold_id) SELECT id, id FROM seeded_orders`, event, sector); err != nil {
		t.Fatal(err)
	}
}

func assertSectorSales(t *testing.T, ctx context.Context, pool *db.Pool, event uuid.UUID, wantSales, wantOutbox int) {
	t.Helper()
	var counter, paid, events int
	err := pool.QueryRow(ctx, `SELECT
		(SELECT paid_seats FROM sector_pricing WHERE event_id = $1),
		(SELECT count(*) FROM orders o JOIN order_items oi ON oi.order_id = o.id WHERE o.event_id = $1 AND o.status = 'paid'),
		(SELECT count(*) FROM outbox WHERE payload->>'event_id' = $1::uuid::text)`, event).Scan(&counter, &paid, &events)
	if err != nil || counter != wantSales || paid != wantSales || events != wantOutbox {
		t.Fatalf("счётчик=%d, оплачено=%d, outbox=%d, ошибка=%v; ожидалось %d/%d/%d", counter, paid, events, err, wantSales, wantSales, wantOutbox)
	}
}
