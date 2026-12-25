//go:build unix

package postgres

import (
	"net"
	"testing"
)

func TestReadable(t *testing.T) {
	piped, other := net.Pipe()
	defer piped.Close()
	defer other.Close()
	if readable(piped) {
		t.Error("a connection without a socket counts as lost")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if readable(c) {
		t.Error("a good connection counts as lost")
	}
	_ = c.Close()
	if !readable(c) {
		t.Error("a closed connection counts as good")
	}
	if !readable(&net.TCPConn{}) {
		t.Error("no connection counts as good")
	}
}
