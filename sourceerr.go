package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
)

// httpStatusError: a server answered with an error status instead of what was asked for.
type httpStatusError struct {
	host string
	code int
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("%s answered HTTP %d", e.host, e.code) }

// unreachable: err means a source couldn't be reached or answered with an error (no network, a
// wrong address, the server down or busy, a bad password), not a bug here. The event log still
// shows it as a warning, but it doesn't open an error report every time the source is retried.
func unreachable(err error) bool {
	var status *httpStatusError
	var netErr net.Error
	return errors.As(err, &status) || errors.As(err, &netErr) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}
