package handlers

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

var kubernetesQuantitySuffixMultipliers = []struct {
	suffix     string
	multiplier float64
}{
	// Binary suffixes first: "Ki" must not be read as "k" plus a stray "i".
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50}, {"Ei", 1 << 60},
	{"n", 1e-9}, {"u", 1e-6}, {"m", 1e-3},
	{"k", 1e3}, {"K", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15}, {"E", 1e18},
}

// parseKubernetesQuantity returns the quantity in base units (cores or bytes).
func parseKubernetesQuantity(quantity string) (float64, error) {
	quantity = strings.TrimSpace(quantity)
	if quantity == "" {
		return 0, fmt.Errorf("empty quantity")
	}
	multiplier := 1.0
	number := quantity
	for _, entry := range kubernetesQuantitySuffixMultipliers {
		if strings.HasSuffix(quantity, entry.suffix) {
			multiplier = entry.multiplier
			number = strings.TrimSuffix(quantity, entry.suffix)
			break
		}
	}
	value, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid quantity %q", quantity)
	}
	return value * multiplier, nil
}

// parseMillicores converts a CPU quantity ("1500m", "2", "250000n") to millicores.
func parseMillicores(quantity string) (int64, error) {
	cores, err := parseKubernetesQuantity(quantity)
	if err != nil {
		return 0, err
	}
	return int64(math.Round(cores * 1000)), nil
}

// parseBytes converts a memory quantity ("4Gi", "123456Ki", "1000") to bytes.
func parseBytes(quantity string) (int64, error) {
	bytes, err := parseKubernetesQuantity(quantity)
	if err != nil {
		return 0, err
	}
	return int64(math.Round(bytes)), nil
}
