package main

import (
	"flag"

	"github.com/bounce-chat/bounce/chat"
	"github.com/bounce-chat/bounce/network/tor"
	"github.com/bounce-chat/bounce/platform"
	"github.com/bounce-chat/bounce/ui"
)

func main() {
	encrypted := flag.Bool("encrypted", false, "start an encrypted device")
	flag.Parse()
	if *encrypted {
		torNet := &tor.Network{}
		chat.StartEncryptedDevice([]chat.Network{torNet}, []string{torNet.Name()}, platform.GetEncrypted())
	} else {
		ui.Main()
	}
}
