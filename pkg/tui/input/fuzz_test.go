package input

import (
	"testing"
	"time"
)

// FuzzInputParser verifies that arbitrary, truncated, or malformed VT/ANSI/CSI-u/
// SGR-mouse/OSC/DCS/UTF-8 byte streams never panic or hang the input decoder.
func FuzzInputParser(f *testing.F) {
	seeds := [][]byte{
		[]byte("hello 世界 👋"),
		[]byte("\x1b"),
		[]byte("\x1b[A\x1b[1;5C\x1b[Z"),
		[]byte("\x1b[97;5u\x1b[13;2u\x1b[27;1:3u"),
		[]byte("\x1b[<0;12;34M\x1b[<0;12;34m\x1b[<64;1;1M"),
		[]byte("\x1b[200~pasted\nmultiline\x1b[201~"),
		[]byte("\x1b[48;40;120;800;1200t"),
		[]byte("\x1b[?997;1n\x1b[?997;2n"),
		[]byte("\x1b]11;rgb:ffff/0000/aaaa\x07"),
		[]byte("\x1bPtmux;\x1b\x1b]52;c;YQ==\x07\x1b\\"),
		[]byte("\x1b_Ga=T,f=100;AAAA\x1b\\"),
		[]byte("\xff\xfe\x1b[\x00\x1b]\x1b"),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		p := NewParser()
		now := time.Unix(1_700_000_000, 0)
		// Feed both all at once and byte-by-byte to stress partial sequence boundaries.
		_ = p.Feed(data, now)
		_ = p.FlushExpired(now.Add(50 * time.Millisecond))

		p2 := NewParser()
		for i := range data {
			_ = p2.Feed(data[i:i+1], now.Add(time.Duration(i)*time.Millisecond))
		}
		_ = p2.FlushExpired(now.Add(time.Duration(len(data)+100) * time.Millisecond))
	})
}
