package domain

import (
	"fmt"
	"math"
	"math/big"

	"github.com/nikolaysavelev/soldout/internal/booking/api"
)

// SeatPrice вычисляет цену по завершённым продажам, округляя один раз до копейки.
func SeatPrice(baseMinor, paidSeats int64) (int64, error) {
	step := paidSeats / 100
	// При 500 ступенях даже одна копейка превышает диапазон int64.
	if baseMinor <= 0 || paidSeats < 0 || step >= 500 {
		return 0, fmt.Errorf("недопустимые параметры цены: база %d, продаж %d", baseMinor, paidSeats)
	}
	exponent := big.NewInt(step)
	numerator := new(big.Int).Exp(big.NewInt(11), exponent, nil)
	numerator.Mul(numerator, big.NewInt(baseMinor))
	denominator := new(big.Int).Exp(big.NewInt(10), exponent, nil)
	numerator.Add(numerator, new(big.Int).Rsh(denominator, 1))
	price := numerator.Quo(numerator, denominator)
	if !price.IsInt64() || price.Int64() > math.MaxInt64/api.MaxTicketsPerUser {
		return 0, fmt.Errorf("цена превышает допустимую сумму за место")
	}
	return price.Int64(), nil
}
