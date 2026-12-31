package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network"
	"github.com/bounce-chat/bounce/platform"
	"github.com/bounce-chat/bounce/ui"
)

func main() {
	encrypted := flag.Bool("encrypted", false, "start an encrypted device")
	relay := flag.Bool("relay", false, "enable relaying traffic for supported networks")
	noRelay := flag.Bool("no-relay", false, "disable relaying traffic for supported networks when running an encrypted device")
	flag.Parse()
	if *relay && *noRelay {
		fmt.Fprintln(os.Stderr, "bounce: -relay and -no-relay cannot both be set")
		os.Exit(2)
	}
	if *encrypted {
		if !*noRelay {
			network.EnableRelay()
		}
		chat.StartEncryptedDevice(network.DefaultNetworks(), platform.GetEncrypted())
	} else {
		if *relay {
			network.EnableRelay()
		}
		ui.Main()
	}
}
