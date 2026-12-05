package lru

import "container/list"

type kv struct{ k, v string }

type Cache struct {
	cap   int
	order *list.List
	items map[string]*list.Element
}

func New(capacity int) *Cache {
	return &Cache{cap: capacity, order: list.New(), items: make(map[string]*list.Element)}
}

func (c *Cache) Get(k string) (string, bool) {
	el, ok := c.items[k]
	if !ok {
		return "", false
	}
	c.order.MoveToFront(el)
	return el.Value.(*kv).v, true
}

func (c *Cache) Put(k, v string) {
	if el, ok := c.items[k]; ok {
		el.Value.(*kv).v = v
		return
	}
	el := c.order.PushFront(&kv{k: k, v: v})
	c.items[k] = el
	if c.order.Len() > c.cap {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.items, last.Value.(*kv).k)
	}
}

func (c *Cache) Delete(k string) {
	if el, ok := c.items[k]; ok {
		c.order.Remove(el)
		delete(c.items, k)
	}
}
