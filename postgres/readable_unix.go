//go:build unix

package postgres

import (
	"net"
	"syscall"
)

// readable reports whether the server closed the connection or sent anything
// that was not read yet. It takes no round trip and does not wait.
func readable(c net.Conn) bool {
	if t, ok := c.(interface{ NetConn() net.Conn }); ok { // *tls.Conn
		c = t.NetConn()
	}
	s, ok := c.(syscall.Conn)
	if !ok {
		return false // from a DialFunc of the caller's
	}
	raw, err := s.SyscallConn()
	if err != nil {
		return true
	}
	waiting := true // also when c is closed and nothing is read
	// Not raw.Read, which waits for any other read to end. pgx leaves one
	// waiting on a connection in the pool, when a write took it over 15 ms. The
	// socket does not block, and tells of its end again after a read did.
	_ = raw.Control(func(fd uintptr) {
		var b [1]byte
		_, _, err := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK)
		waiting = err != syscall.EAGAIN && err != syscall.EWOULDBLOCK
	})
	return waiting
}
