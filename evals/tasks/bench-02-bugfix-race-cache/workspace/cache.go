package cache

import "time"

type entry struct {
	val     string
	expires time.Time
}

type Cache struct {
	items map[string]entry
}

func New() *Cache { return &Cache{items: make(map[string]entry)} }

func (c *Cache) Set(k, v string, ttl time.Duration) {
	c.items[k] = entry{val: v, expires: time.Now().Add(ttl)}
}

func (c *Cache) Get(k string) (string, bool) {
	e, ok := c.items[k]
	if !ok || time.Now().After(e.expires) {
		return "", false
	}
	return e.val, true
}
