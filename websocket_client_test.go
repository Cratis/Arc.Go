// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// A tiny independent RFC fixture client exercises actual masked/fragmented wire
// frames, not the server's library encoder. It is not a production transport.
type wireWSClient struct {
	connection net.Conn
	reader     *bufio.Reader
}

func openWireWS(t *testing.T, server *httptest.Server, path string, headers http.Header) (*wireWSClient, *http.Response) {
	t.Helper()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader, response := requireWireWSUpgradeHeaders(t, conn, server.URL+path, headers)
	return &wireWSClient{conn, reader}, response
}

func requireWireWSUpgradeHeaders(t *testing.T, conn net.Conn, endpoint string, headers http.Header) (*bufio.Reader, *http.Response) {
	t.Helper()
	r, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header = headers.Clone()
	if r.Header == nil {
		r.Header = http.Header{}
	}
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	if err := r.Write(conn); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, r)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode == 101 {
		switch {
		case response.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=", response.Header.Get("Sec-WebSocket-Extensions") != "":
			t.Fatal(response.Header)
		}
	}
	return reader, response
}

func (c *wireWSClient) frame(t *testing.T, opcode byte, fin bool, body []byte) {
	t.Helper()
	first := opcode
	if fin {
		first |= 0x80
	}
	frame := []byte{first}
	switch {
	case len(body) < 126:
		frame = append(frame, 0x80|byte(len(body)))
	case len(body) <= 65535:
		frame = append(frame, 0x80|126, byte(len(body)>>8), byte(len(body)))
	default:
		t.Fatal("oversized test frame")
	}
	mask := [4]byte{1, 2, 3, 4}
	frame = append(frame, mask[:]...)
	for i, b := range body {
		frame = append(frame, b^mask[i%4])
	}
	if _, err := c.connection.Write(frame); err != nil {
		t.Fatal(err)
	}
}
func (c *wireWSClient) send(t *testing.T, message any) {
	t.Helper()
	body, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	c.frame(t, 1, true, body)
}
func (c *wireWSClient) read(t *testing.T) (map[string]any, error) {
	t.Helper()
	var message []byte
	for {
		flags, body, err := c.readWireWSDataFrame(t)
		if err != nil {
			return nil, err
		}
		message = append(message, body...)
		if flags&0x80 != 0 {
			break
		}
	}
	var result map[string]any
	if err := json.Unmarshal(message, &result); err != nil {
		return nil, err
	}
	return result, nil
}
func (c *wireWSClient) readWireWSDataFrame(t *testing.T) (byte, []byte, error) {
	t.Helper()
	for {
		flags, body, err := c.readWireWSFrame(t)
		if err != nil {
			return 0, nil, err
		}
		opcode := flags & 15
		switch opcode {
		case 0, 1:
			return flags, body, nil
		}
		if err := c.handleWireWSControlFrame(t, opcode, body); err != nil {
			return 0, nil, err
		}
	}
}

func (c *wireWSClient) handleWireWSControlFrame(t *testing.T, opcode byte, body []byte) error {
	t.Helper()
	switch opcode {
	case 8:
		c.frame(t, 8, true, body)
		return io.EOF
	case 9:
		c.frame(t, 10, true, body)
		return nil
	case 10:
		return nil
	default:
		return fmt.Errorf("unexpected server opcode %d", opcode)
	}
}

func (c *wireWSClient) readWireWSFrame(t *testing.T) (byte, []byte, error) {
	t.Helper()
	var head [2]byte
	if _, err := io.ReadFull(c.reader, head[:]); err != nil {
		return 0, nil, err
	}
	if head[0]&0x70 != 0 || head[1]&0x80 != 0 {
		t.Fatal("compression/masking on server frame", head)
	}
	length, err := readWireWSFrameLength(c.reader, head[1])
	if err != nil {
		return 0, nil, err
	}
	if length > 1<<20 {
		t.Fatal("unbounded test input", length)
	}
	body := make([]byte, int(length))
	if _, err := io.ReadFull(c.reader, body); err != nil {
		return 0, nil, err
	}
	return head[0], body, nil
}

func readWireWSFrameLength(reader *bufio.Reader, flags byte) (uint64, error) {
	var size [8]byte
	var encoded []byte
	switch length := uint64(flags & 0x7f); length {
	case 126:
		encoded = size[6:] // Right-align the 16-bit length in the zeroed buffer.
	case 127:
		encoded = size[:]
	default:
		return length, nil
	}
	if _, err := io.ReadFull(reader, encoded); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(size[:]), nil
}

func (c *wireWSClient) message(t *testing.T) map[string]any {
	t.Helper()
	message, err := c.read(t)
	if err != nil {
		t.Fatal(err)
	}
	return message
}
