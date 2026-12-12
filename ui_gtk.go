//go:build ((linux && !android) || freebsd || openbsd) && !fyne

package main

import "github.com/bounce-chat/bounce/ui/gtk"

func runUI() {
	gtk.Main()
}
