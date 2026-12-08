package quota

import "errors"

func Check(used, limit int) error {
	if used > limit {
		return errors.New("limit exceeded")
	}
	return nil
}
