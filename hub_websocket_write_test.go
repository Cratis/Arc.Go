// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
)

// A write can lose its socket to the connection ending before the writer's own derived context
// reports it; Shutdown must then see an orderly close, not a transport failure.
func TestAWriteThatLostItsSocketToTheConnectionEndingIsACancellation(t *testing.T) {
	ended, end := context.WithCancel(context.Background())
	end()
	closed := fmt.Errorf("failed to write msg: %w", net.ErrClosed)
	if err := connectionWriteOutcome(ended, closed); !errors.Is(err, context.Canceled) || !errors.Is(err, net.ErrClosed) {
		t.Fatal("a closed socket after the connection ended is its cancellation", err)
	}
	if err := connectionWriteOutcome(context.Background(), closed); !errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) {
		t.Fatal("a closed socket on a live connection stays a transport failure", err)
	}
	if err := connectionWriteOutcome(ended, io.ErrUnexpectedEOF); !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.Canceled) {
		t.Fatal("any other failure stays as it is", err)
	}
}
