//go:build unix

package postgres

import (
	"net"
	"testing"
	"time"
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

// pgx leaves a read in the background when a write was slow. The look must
// neither wait for it nor miss that the server closes the connection.
func TestReadableDuringRead(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{})
	go func() {
		_, _ = c.Read(make([]byte, 1))
		close(read)
	}()
	time.Sleep(20 * time.Millisecond) // until it waits
	look := func() bool {
		seen := make(chan bool, 1)
		go func() { seen <- readable(c) }()
		select {
		case lost := <-seen:
			return lost
		case <-time.After(5 * time.Second):
			_ = c.Close()
			t.Fatal("the look waits for the read")
			return false
		}
	}
	if look() {
		t.Error("a good connection counts as lost")
	}
	_ = server.Close()
	<-read
	if !look() {
		t.Error("a connection that the server closed counts as good")
	}
	_ = c.Close()
}
