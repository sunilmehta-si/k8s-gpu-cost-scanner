package report

import (
	"math"
	"strings"
	"testing"
)

func TestMoney(t *testing.T) {
	cases := map[string]string{
		money(1234567.891, "USD"): "$1,234,567.89",
		money(0.5, "usd"):         "$0.50",
		money(-12, "USD"):         "-$12.00",
		money(999.999, "EUR"):     "1,000.00 EUR",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestGroupedAndCount(t *testing.T) {
	for got, want := range map[string]string{
		grouped(100, 0): "100", grouped(1000, 0): "1,000", grouped(-1234.5, 1): "-1,234.5", grouped(math.NaN(), 1): "n/a",
		count(950): "950", count(12345): "12.3K", count(4.5e6): "4.5M", count(1.2e9): "1.2B",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestCountAtTheEdgeOfAUnit(t *testing.T) {
	for _, c := range []struct {
		v    float64
		want string
	}{
		{999_949, "999.9K"}, {999_960, "1.0M"}, {-999_960, "-1.0M"}, {999_949_999, "999.9M"}, {999_960_000, "1.0B"},
	} {
		if got := count(c.v); got != c.want {
			t.Errorf("count(%g) = %q, want %q", c.v, got, c.want)
		}
	}
}

func TestWrap(t *testing.T) {
	lines := wrap("the quick brown fox jumps over the lazy dog", 10)
	for _, l := range lines {
		if len(l) > 10 {
			t.Errorf("line %q is too long", l)
		}
	}
	if strings.Join(lines, " ") != "the quick brown fox jumps over the lazy dog" {
		t.Errorf("wrap lost words: %q", lines)
	}
	if got := truncate("abcdefgh", 5); got != "abcd…" {
		t.Errorf("truncate = %q", got)
	}
}

// The figures the caller gave are printed as given: electricity is priced to a tenth of a cent and finer, and a clean
// grid's intensity is a few grams. Rounded to cents, the line did not add up: 1,000 kWh at 0.085 was "$85.00 of
// electricity at $0.09/kWh".
func TestEnergyLinesPrintTheRatesAsGiven(t *testing.T) {
	for _, c := range []struct {
		price, carbon float64
		want          string
	}{
		{0.085, 385, "385.0 kg CO2e at 385 g CO2e/kWh; $85.00 of electricity at $0.085/kWh"},
		{0.0042, 0.4, "0.4 kg CO2e at 0.4 g CO2e/kWh; $4.20 of electricity at $0.0042/kWh"},
		{0.1, 24.5, "24.5 kg CO2e at 24.5 g CO2e/kWh; $100.00 of electricity at $0.10/kWh"},
	} {
		r := sampleReport()
		r.Summary.CarbonIntensity, r.Summary.EmissionsKg = c.carbon, c.carbon
		r.Summary.EnergyPrice, r.Summary.EnergyCost = c.price, 1000*c.price
		if got := strings.Join(energyLines(r), "; "); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}
