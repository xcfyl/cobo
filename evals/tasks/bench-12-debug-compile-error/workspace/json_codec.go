package codec

import (
	"encoding/json"
	"fmt"
)

type JSONCodec struct{}

func (JSONCodec) Encode(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}
