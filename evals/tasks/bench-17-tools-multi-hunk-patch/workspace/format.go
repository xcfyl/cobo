package money

import "fmt"

func Format(m Money) string {
	return fmt.Sprintf("$%d.%02d", m.Cents/100, m.Cents%100)
}
