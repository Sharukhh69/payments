package notification

import (
	"fmt"
	"strings"
)

// FormatMoney formats integer minor units (e.g. cents) into an exact currency
// string without using floating-point arithmetic.
func FormatMoney(amountMinor int64, currency string) string {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur == "" {
		cur = "USD"
	}

	sign := ""
	var abs uint64
	if amountMinor < 0 {
		sign = "-"
		abs = uint64(-(amountMinor + 1)) + 1
	} else {
		abs = uint64(amountMinor)
	}

	switch cur {
	case "JPY", "KRW":
		return fmt.Sprintf("%s%d %s", sign, abs, cur)
	default:
		major := abs / 100
		minor := abs % 100
		return fmt.Sprintf("%s%d.%02d %s", sign, major, minor, cur)
	}
}
