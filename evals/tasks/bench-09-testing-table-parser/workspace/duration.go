package dur

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

func Parse(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") {
		return 0, errors.New("invalid duration")
	}
	var total time.Duration
	for len(s) > 0 {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || i == len(s) {
			return 0, errors.New("missing number or unit")
		}
		n, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, err
		}
		s = s[i:]
		switch {
		case strings.HasPrefix(s, "ms"):
			total += time.Duration(n) * time.Millisecond
			s = s[2:]
		case strings.HasPrefix(s, "s"):
			total += time.Duration(n) * time.Second
			s = s[1:]
		case strings.HasPrefix(s, "m"):
			total += time.Duration(n) * time.Minute
			s = s[1:]
		case strings.HasPrefix(s, "h"):
			total += time.Duration(n) * time.Hour
			s = s[1:]
		default:
			return 0, errors.New("unknown unit")
		}
	}
	return total, nil
}
