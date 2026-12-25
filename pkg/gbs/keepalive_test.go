package gbs

import (
	"net"
	"testing"
)

func TestKeepaliveSourceMismatch(t *testing.T) {
	a := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5060}
	b := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5061}
	if keepaliveSourceMismatch(nil, a) || keepaliveSourceMismatch(a, nil) {
		t.Fatal("空地址不应判定为来源冲突")
	}
	if keepaliveSourceMismatch(a, a) {
		t.Fatal("相同来源地址不应判定为冲突")
	}
	if !keepaliveSourceMismatch(a, b) {
		t.Fatal("不同端口的心跳来源应判定为冲突")
	}
}
