package replay

import (
	"fmt"
	"strconv"
	"strings"
)

// PriceAt resolves the historical FullNode "timestamp:price,..." format (sun).
// java-tron's JsonRpcApiUtil.parseEnergyFee uses a STRICT comparison: the
// maintenance block at the change timestamp still executes at the old price.
func PriceAt(history string, blockTimestamp int64) (int64, error) {
	var value int64
	last := int64(-1)
	for i, entry := range strings.Split(history, ",") {
		timeText, priceText, ok := strings.Cut(entry, ":")
		at, e1 := strconv.ParseInt(timeText, 10, 64)
		price, e2 := strconv.ParseInt(priceText, 10, 64)
		if !ok || e1 != nil || e2 != nil || at < 0 || at <= last || price <= 0 || i == 0 && at != 0 {
			return 0, fmt.Errorf("replay: invalid price history entry %d", i)
		}
		last = at
		if at < blockTimestamp {
			value = price
		}
	}
	if value == 0 {
		return 0, fmt.Errorf("replay: no effective price at %d", blockTimestamp)
	}
	return value, nil
}
