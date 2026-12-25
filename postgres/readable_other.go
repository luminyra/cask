//go:build !unix

package postgres

import "net"

// readable cannot tell here, which leaves pgx's ping after a second.
func readable(net.Conn) bool { return false }
