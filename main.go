package main

import (
	"flag"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network"
	"github.com/bounce-chat/bounce/platform"
	"github.com/bounce-chat/bounce/ui"
)

func main() {
	encrypted := flag.Bool("encrypted", false, "start an encrypted device")
	noRelay := flag.Bool("no-relay", false, "disable relaying traffic for supported networks when running an encrypted device")
	networksFlag := flag.String("networks", "", "comma-separated overlay network preference (e.g. tor,i2p or i2p or tor)")
	flag.Parse()
	if *networksFlag != "" {
		network.SetOverride(*networksFlag)
	}
	if *encrypted {
		networks := network.DefaultNetworks()
		if !*noRelay {
			for _, netProvider := range networks {
				netProvider.Relay()
			}
		}
		chat.StartEncryptedDevice(networks, platform.GetEncrypted())
	} else {
		ui.Main()
	}
}
