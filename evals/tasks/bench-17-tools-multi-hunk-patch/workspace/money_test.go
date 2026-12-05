package money

import "testing"

func TestMoneyCurrency(t *testing.T) {
	a := Money{Cents: 1250, Currency: "USD"}
	b := Money{Cents: 305, Currency: "USD"}
	sum, err := Add(a, b)
	if err != nil || Format(sum) != "USD 15.55" {
		t.Fatalf("sum = %+v (%v) fmt=%q", sum, err, Format(sum))
	}
	if _, err := Add(a, Money{Cents: 100, Currency: "EUR"}); err == nil {
		t.Fatal("expected mismatch error for USD + EUR")
	}
}
