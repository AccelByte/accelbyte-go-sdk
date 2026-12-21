// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"errors"
	"sync"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

var errNotFound = errors.New("token not found")

// NoOpTokenStorage discards all saves. Load always returns not-found.
type NoOpTokenStorage struct{}

func NewNoOpTokenStorage() accelbyte.TokenStorage { return &NoOpTokenStorage{} }

func (n *NoOpTokenStorage) Save(_ string, _ *accelbyte.TokenData) error { return nil }
func (n *NoOpTokenStorage) Load(_ string) (*accelbyte.TokenData, error) {
	return nil, errNotFound
}
func (n *NoOpTokenStorage) Delete(_ string) error { return nil }

// InMemoryTokenStorage stores tokens in a thread-safe map. Tokens are lost on restart.
type InMemoryTokenStorage struct {
	mu     sync.RWMutex
	tokens map[string]*accelbyte.TokenData
}

func NewInMemoryTokenStorage() accelbyte.TokenStorage {
	return &InMemoryTokenStorage{tokens: make(map[string]*accelbyte.TokenData)}
}

func (s *InMemoryTokenStorage) Save(key string, token *accelbyte.TokenData) error {
	if token == nil {
		return &accelbyte.Error{
			Kind:    accelbyte.ErrorKindConfigError,
			Source:  accelbyte.ErrorSourceAuth,
			Message: "TokenStorage.Save: token must not be nil",
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *token // shallow copy — isolates stored value from caller mutations
	s.tokens[key] = &cp
	return nil
}

func (s *InMemoryTokenStorage) Load(key string) (*accelbyte.TokenData, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tokens[key]
	if !ok {
		return nil, errNotFound
	}
	cp := *t // shallow copy — isolates returned value from future Save calls
	return &cp, nil
}

func (s *InMemoryTokenStorage) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, key)
	return nil
}
