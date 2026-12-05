package money

import "errors"

var _ = errors.New

func Add(a, b Money) (Money, error) {
	return Money{Cents: a.Cents + b.Cents}, nil
}
