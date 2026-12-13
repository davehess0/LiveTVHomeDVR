package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"testing"
)

func TestUnreachable(t *testing.T) {
	dial := &url.Error{Op: "Get", URL: "http://x", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	for _, c := range []struct {
		err  error
		want bool
	}{
		{fmt.Errorf("guide (github.com): %w", &httpStatusError{"github.com", 504}), true},
		{fmt.Errorf("playlist: %w", dial), true},
		{fmt.Errorf("tuner didn't answer: %w", context.DeadlineExceeded), true},
		{fmt.Errorf("playlist: %w", io.ErrUnexpectedEOF), true},
		{errors.New("not a readable XMLTV guide (bad XML)"), false},
		{fmt.Errorf("unknown source type %q", "x"), false},
	} {
		if got := unreachable(c.err); got != c.want {
			t.Errorf("unreachable(%v) = %v, want %v", c.err, got, c.want)
		}
	}
	if s := (&httpStatusError{"github.com", 504}).Error(); s != "github.com answered HTTP 504" {
		t.Errorf("message changed: %q", s)
	}
}
