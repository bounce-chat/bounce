//go:build fyne || !((linux && !android) || freebsd || openbsd)

package ui

import "github.com/bounce-chat/bounce/ui/fyneui"

func Main() {
	fyneui.Main()
}
