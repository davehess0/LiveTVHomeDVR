package main

import (
	"context"
	"net/http"
)

func contextWithCancel(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithCancel(r.Context())
}

func (s *RecStore) isDirty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirty
}
