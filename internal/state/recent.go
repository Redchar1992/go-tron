package state

import "github.com/Redchar1992/go-tron/internal/block"

var recentBlockPrefix = []byte("rb/")

func (s *State) RecentBlock(key []byte) ([]byte, error) {
	return s.DB.Get(nsKey(recentBlockPrefix, key))
}

// SaveRecentBlock overwrites the 16-bit ring slot in the enclosing block session.
func (s *State) SaveRecentBlock(id []byte) error {
	k, v, e := block.RecentReference(id)
	if e != nil {
		return e
	}
	return s.DB.Put(nsKey(recentBlockPrefix, k), v)
}
