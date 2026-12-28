package contract

import (
	"encoding/json"
	"math/big"
	"strings"
)

// ParseUSD reads a provider credit amount. One credit is one US dollar.
// Missing, negative or non-numeric values are unknown. Zero is a known free charge.
func ParseUSD(raw json.RawMessage) json.Number {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return ""
	}
	s, ok := CanonicalUSD(string(n))
	if !ok {
		return ""
	}
	return json.Number(s)
}

func CanonicalUSD(s string) (string, bool) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok || r.Sign() < 0 {
		return "", false
	}
	return formatRat(r), true
}

func AddUSD(a, b json.Number) json.Number {
	if a == "" {
		a = "0"
	}
	if b == "" {
		return a
	}
	ra, oka := new(big.Rat).SetString(string(a))
	rb, okb := new(big.Rat).SetString(string(b))
	if !oka || !okb {
		return a
	}
	return json.Number(formatRat(ra.Add(ra, rb)))
}

func formatRat(r *big.Rat) string {
	if r.Sign() == 0 {
		return "0"
	}
	num := new(big.Int).Abs(r.Num())
	den := new(big.Int).Set(r.Denom())
	g := new(big.Int).GCD(nil, nil, num, den)
	num.Div(num, g)
	den.Div(den, g)
	twos, fives := 0, 0
	two, five, zero := big.NewInt(2), big.NewInt(5), big.NewInt(0)
	for new(big.Int).Mod(den, two).Cmp(zero) == 0 {
		den.Div(den, two)
		twos++
	}
	for new(big.Int).Mod(den, five).Cmp(zero) == 0 {
		den.Div(den, five)
		fives++
	}
	if den.Cmp(big.NewInt(1)) != 0 {
		return strings.TrimRight(strings.TrimRight(r.FloatString(32), "0"), ".")
	}
	scale := twos
	if fives > scale {
		scale = fives
	}
	if n := scale - twos; n > 0 {
		num.Mul(num, new(big.Int).Exp(two, big.NewInt(int64(n)), nil))
	}
	if n := scale - fives; n > 0 {
		num.Mul(num, new(big.Int).Exp(five, big.NewInt(int64(n)), nil))
	}
	digits := num.String()
	if scale == 0 {
		return digits
	}
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale-len(digits)+1) + digits
	}
	i := len(digits) - scale
	frac := strings.TrimRight(digits[i:], "0")
	if frac == "" {
		return digits[:i]
	}
	return digits[:i] + "." + frac
}
