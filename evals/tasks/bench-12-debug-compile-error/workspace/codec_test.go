package codec

import "testing"

func TestJSONCodec(t *testing.T) {
	var c Codec = JSONCodec{}
	out, err := c.Encode(map[string]int{"ok": 1})
	if err != nil || string(out) != `{"ok":1}` {
		t.Fatalf("Encode = %q (%v)", out, err)
	}
}
