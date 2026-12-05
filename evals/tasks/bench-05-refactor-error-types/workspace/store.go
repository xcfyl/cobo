package kv

import "errors"

type Store struct{ data map[string]string }

func NewStore() *Store { return &Store{data: map[string]string{"hello": "world"}} }

func (s *Store) Get(key string) (string, error) {
	v, ok := s.data[key]
	if !ok {
		return "", errors.New("missing key: " + key)
	}
	return v, nil
}
