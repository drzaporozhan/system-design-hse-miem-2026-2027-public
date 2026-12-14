package domain

import "testing"

func TestSeatPrice(t *testing.T) {
	for _, tt := range []struct{ base, paid, want int64 }{
		{200000, 0, 200000}, {200000, 99, 200000}, {200000, 100, 220000},
		{200000, 199, 220000}, {200000, 200, 242000}, {5, 100, 6}, {5, 200, 6},
	} {
		if got, err := SeatPrice(tt.base, tt.paid); err != nil || got != tt.want {
			t.Errorf("SeatPrice(%d, %d) = %d, %v; ожидалось %d", tt.base, tt.paid, got, err, tt.want)
		}
	}
	if _, err := SeatPrice(1, 50000); err == nil {
		t.Fatal("ожидалась ошибка переполнения")
	}
}
