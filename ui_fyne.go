//go:build fyne || !((linux && !android) || freebsd || openbsd)

package main

import "github.com/bounce-chat/bounce/ui/fyneui"

func runUI() {
	fyneui.Main()
}
