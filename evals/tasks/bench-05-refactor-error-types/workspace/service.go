package kv

import (
	"errors"
	"strings"
)

type Service struct{ store *Store }

func NewService(s *Store) *Service { return &Service{store: s} }

func (s *Service) Lookup(key string) (string, error) {
	if strings.TrimSpace(key) == "" {
		return "", errors.New("key is required")
	}
	return s.store.Get(key)
}
