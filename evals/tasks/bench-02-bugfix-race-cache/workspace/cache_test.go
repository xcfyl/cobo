package cache

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestConcurrentAccess(t *testing.T) {
	c := New()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				key := fmt.Sprintf("k-%d", i%10)
				c.Set(key, fmt.Sprintf("v-%d-%d", id, i), time.Minute)
				c.Get(key)
			}
		}(g)
	}
	wg.Wait()
	c.Set("short", "x", 5*time.Millisecond)
	time.Sleep(15 * time.Millisecond)
	if _, ok := c.Get("short"); ok {
		t.Fatal("expired key should not be returned")
	}
}
