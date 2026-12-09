package lib

import (
	"bufio"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttputil"
)

func TestServerConfigConnectionRecyclingParsing(t *testing.T) {
	var cfg ServerConfig
	if err := json.Unmarshal([]byte(`{"read_buffer_size":65536,"max_requests_per_conn":500,"idle_timeout_seconds":60}`), &cfg); err != nil {
		t.Fatal(err)
	}
	srv := &fasthttp.Server{}
	cfg.ApplyConnectionRecycling(srv)
	if srv.MaxRequestsPerConn != 500 || srv.IdleTimeout != 60*time.Second {
		t.Fatalf("got %d / %v", srv.MaxRequestsPerConn, srv.IdleTimeout)
	}
	if srv.ReadTimeout != 0 || srv.WriteTimeout != 0 {
		t.Fatal("read/write timeouts must stay unset")
	}

	var def ServerConfig
	if err := json.Unmarshal([]byte(`{"read_buffer_size":65536}`), &def); err != nil {
		t.Fatal(err)
	}
	srv = &fasthttp.Server{}
	def.ApplyConnectionRecycling(srv)
	if srv.MaxRequestsPerConn != 0 || srv.IdleTimeout != 0 {
		t.Fatalf("defaults must be unset, got %d / %v", srv.MaxRequestsPerConn, srv.IdleTimeout)
	}
}

// serveAndCount returns, per connection opened, whether the n-th response said close.
func connectionClosedAfter(t *testing.T, maxReqs, total int) (closeSeen []bool, dials int) {
	t.Helper()
	ln := fasthttputil.NewInmemoryListener()
	srv := &fasthttp.Server{Handler: func(ctx *fasthttp.RequestCtx) { ctx.SetBodyString("ok") }}
	(&ServerConfig{MaxRequestsPerConn: maxReqs}).ApplyConnectionRecycling(srv)
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Shutdown() }()

	var conn net.Conn
	var br *bufio.Reader
	for i := 0; i < total; i++ {
		if conn == nil {
			c, err := ln.Dial()
			if err != nil {
				t.Fatal(err)
			}
			conn, br, dials = c, bufio.NewReader(c), dials+1
		}
		if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		var resp fasthttp.Response
		if err := resp.Read(br); err != nil {
			t.Fatalf("response %d: %v", i+1, err)
		}
		closeSeen = append(closeSeen, resp.ConnectionClose())
		if resp.ConnectionClose() {
			conn.Close()
			conn = nil
		}
	}
	return closeSeen, dials
}

func TestMaxRequestsPerConnClosesConnection(t *testing.T) {
	closed, dials := connectionClosedAfter(t, 2, 3)
	if closed[0] || !closed[1] || closed[2] {
		t.Fatalf("Connection: close flags = %v, want [false true false]", closed)
	}
	if dials != 2 {
		t.Fatalf("dials = %d, want 2", dials)
	}
}

func TestMaxRequestsPerConnZeroKeepsConnectionOpen(t *testing.T) {
	closed, dials := connectionClosedAfter(t, 0, 5)
	for i, c := range closed {
		if c {
			t.Fatalf("response %d unexpectedly closed", i+1)
		}
	}
	if dials != 1 {
		t.Fatalf("dials = %d, want 1", dials)
	}
}
