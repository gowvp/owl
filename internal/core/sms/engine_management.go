package sms

import (
	"fmt"
	"net/netip"

	"github.com/gowvp/owl/pkg/zlm"
)

// SetEmbeddedManagement publishes the internal address of the running Go-ZLM
// instance. Clearing it restores the legacy host, port and secret. Nothing is
// written to the media node, settings file or playback address.
func (n *NodeManager) SetEmbeddedManagement(address, secret string) error {
	driver, ok := n.drivers[ProtocolZLMediaKit].(*ZLMDriver)
	if !ok {
		return fmt.Errorf("ZLM 管理客户端未初始化")
	}
	if address == "" && secret == "" {
		driver.embeddedManagement.Store(nil)
		return nil
	}
	target, err := netip.ParseAddrPort(address)
	if err != nil || target.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) || target.Port() == 0 || secret == "" {
		return fmt.Errorf("内置 ZLM 管理 API 需要 127.0.0.1 地址、有效端口和密钥")
	}
	driver.embeddedManagement.Store(&zlm.Config{URL: "http://" + target.String(), Secret: secret})
	return nil
}

// ZLMManagementClient returns the same management target used by the driver.
// Preview jobs must not use the separate public playback port for this API.
func (n *NodeManager) ZLMManagementClient(server *MediaServer) zlm.Engine {
	if n != nil {
		if driver, ok := n.drivers[ProtocolZLMediaKit].(*ZLMDriver); ok {
			return driver.withConfig(server)
		}
	}
	return zlm.NewEngine().SetConfig(externalManagementConfig(server))
}
