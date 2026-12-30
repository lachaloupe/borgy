package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Size is a number of bytes, as in 512M or 4G: the units are powers of 1024.
type Size int64

const units = "KMGT"

func (s *Size) UnmarshalText(text []byte) error {
	number := strings.TrimSuffix(strings.TrimSuffix(strings.ToUpper(string(text)), "B"), "I")
	scale := 1.0
	if number != "" {
		if i := strings.IndexByte(units, number[len(number)-1]); i >= 0 {
			number, scale = number[:len(number)-1], math.Pow(1024, float64(i+1))
		}
	}
	n, err := strconv.ParseFloat(number, 64)
	if err != nil || !(n >= 0 && n*scale < math.MaxInt64) {
		return fmt.Errorf("%q isn't a size such as 512M or 4G", text)
	}
	*s = Size(n * scale)
	return nil
}

func (s Size) String() string {
	n, unit := float64(s), ""
	for i := 0; i < len(units) && n >= 1024; i++ {
		n, unit = n/1024, units[i:i+1]
	}
	return strconv.FormatFloat(math.Round(n*10)/10, 'f', -1, 64) + unit
}
