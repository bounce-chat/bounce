//go:build ((linux && !android) || freebsd || openbsd) && !fyne

package ui

import "github.com/bounce-chat/bounce/ui/gtk"

func Main() {
	gtk.Main()
}
