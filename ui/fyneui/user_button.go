package fyneui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/bounce-chat/bounce/ui/i18n"
)

func newUserButton(icon *defaultImage, name string, admin bool, clicked func()) *userButton {
	// TODO: create the icon here by getting it from the user?

	ub := &userButton{
		icon: icon,
		name: widget.NewRichText(
			&widget.TextSegment{
				Text: name,
				Style: widget.RichTextStyle{
					SizeName: theme.SizeNameText,
				},
			},
		),
		clicked: clicked,
	}
	ub.admin = &canvas.Text{
		Text:     "",
		TextSize: theme.TextSize() * 0.75,
		Color:    theme.Color(theme.ColorNamePlaceHolder),
		TextStyle: fyne.TextStyle{
			Italic: true,
		},
	}
	if admin {
		ub.admin.Text = i18n.GroupInfoAdmin()
	}

	ub.subtitle = &canvas.Text{
		Text:     "",
		TextSize: theme.TextSize() * 0.8,
		Color:    theme.Color(theme.ColorNamePlaceHolder),
	}
	ub.subtitle.Hide()

	ub.name.Truncation = fyne.TextTruncateEllipsis
	ub.background = canvas.NewRectangle(color.Transparent)
	ub.background.CornerRadius = theme.InputRadiusSize()

	ub.ExtendBaseWidget(ub)
	return ub
}

func (ub *userButton) setSubtitle(text string) {
	ub.subtitle.Text = text
	if text == "" {
		ub.subtitle.Hide()
	} else {
		ub.subtitle.Show()
	}
	ub.Refresh()
}

func (ub *userButton) setBadge(text string) {
	ub.admin.Text = text
	ub.Refresh()
}

type userButton struct {
	widget.BaseWidget
	icon       *defaultImage
	name       *widget.RichText
	subtitle   *canvas.Text
	admin      *canvas.Text
	background *canvas.Rectangle
	hovered    bool
	noHover    bool
	clicked    func()
}

func (ub *userButton) Tapped(*fyne.PointEvent) {
	if ub.clicked != nil {
		ub.clicked()
	}
}

func (ub *userButton) MouseIn(*desktop.MouseEvent) {
	if ub.clicked == nil {
		return
	}
	ub.hovered = true

	ub.applyTheme()
}

func (ub *userButton) MouseMoved(*desktop.MouseEvent) {
}

func (ub *userButton) MouseOut() {
	if ub.clicked == nil {
		return
	}
	ub.hovered = false

	ub.applyTheme()
}

func (ub *userButton) applyTheme() {
	ub.background.FillColor = ub.buttonColor()
	ub.background.CornerRadius = theme.InputRadiusSize()
	ub.background.Refresh()
	ub.Refresh()
}

func (ub *userButton) buttonColor() color.Color {
	if ub.hovered && !ub.noHover {
		bg := theme.ButtonColor()
		return blendColor(bg, theme.HoverColor())
	}
	return color.Transparent
}

func blendColor(under, over color.Color) color.Color {
	// This alpha blends with the over operator, and accounts for RGBA() returning alpha-premultiplied values
	dstR, dstG, dstB, dstA := under.RGBA()
	srcR, srcG, srcB, srcA := over.RGBA()

	srcAlpha := float32(srcA) / 0xFFFF
	dstAlpha := float32(dstA) / 0xFFFF

	outAlpha := srcAlpha + dstAlpha*(1-srcAlpha)
	outR := srcR + uint32(float32(dstR)*(1-srcAlpha))
	outG := srcG + uint32(float32(dstG)*(1-srcAlpha))
	outB := srcB + uint32(float32(dstB)*(1-srcAlpha))
	// We create an RGBA64 here because the color components are already alpha-premultiplied 16-bit values (they're just stored in uint32s).
	return color.RGBA64{R: uint16(outR), G: uint16(outG), B: uint16(outB), A: uint16(outAlpha * 0xFFFF)}

}

func (ub *userButton) CreateRenderer() fyne.WidgetRenderer {
	ub.ExtendBaseWidget(ub)

	ubr := &userButtonRenderer{
		ub: ub,
		objects: []fyne.CanvasObject{
			ub.background,
			ub.icon,
			ub.name,
			ub.subtitle,
			ub.admin,
		},
	}

	return ubr
}

type userButtonRenderer struct {
	ub      *userButton
	objects []fyne.CanvasObject
}

func (ubr *userButtonRenderer) Destroy() {}

func (ubr *userButtonRenderer) Layout(size fyne.Size) {
	ubr.ub.background.Resize(size)

	iconSize := ubr.ub.icon.MinSize()
	adminSize := ubr.ub.admin.MinSize()

	nameWidth := size.Width - theme.Padding()*3 - iconSize.Width - adminSize.Width
	if nameWidth < 0 {
		nameWidth = 0
	}

	leftoverIconHeight := size.Height - iconSize.Height
	ubr.ub.icon.Move(fyne.Position{
		X: theme.Padding(),
		Y: leftoverIconHeight / 2,
	})

	nameSize := ubr.ub.name.MinSize()
	if ubr.ub.subtitle.Visible() {
		subSize := ubr.ub.subtitle.MinSize()
		totalH := nameSize.Height + subSize.Height - theme.Padding()/2
		startY := (size.Height - totalH) / 2
		ubr.ub.name.Resize(fyne.Size{Width: nameWidth, Height: nameSize.Height})
		ubr.ub.name.Move(fyne.Position{
			X: theme.Padding() + iconSize.Width,
			Y: startY,
		})
		ubr.ub.subtitle.Resize(fyne.Size{Width: nameWidth, Height: subSize.Height})
		ubr.ub.subtitle.Move(fyne.Position{
			X: theme.Padding()*2 + iconSize.Width,
			Y: startY + nameSize.Height - theme.Padding()/2,
		})
	} else {
		ubr.ub.name.Resize(fyne.Size{
			Height: size.Height,
			Width:  nameWidth,
		})
		leftoverNameHeight := size.Height - nameSize.Height
		ubr.ub.name.Move(fyne.Position{
			X: theme.Padding() + iconSize.Width,
			Y: leftoverNameHeight / 2,
		})
	}

	leftoverAdminHeight := size.Height - adminSize.Height
	ubr.ub.admin.Move(fyne.Position{
		X: size.Width - theme.Padding() - adminSize.Width,
		Y: leftoverAdminHeight / 2,
	})
}

func (ubr *userButtonRenderer) MinSize() fyne.Size {
	minHeight := ubr.ub.icon.MinSize().Height + theme.Padding()*2
	textHeight := ubr.ub.name.MinSize().Height
	if ubr.ub.subtitle.Visible() {
		textHeight += ubr.ub.subtitle.MinSize().Height
	}
	if textHeight > minHeight {
		minHeight = textHeight
	}

	width := theme.Padding()*2 + ubr.ub.icon.MinSize().Width + 60
	if ubr.ub.admin.Visible() && ubr.ub.admin.Text != "" {
		width += theme.Padding()*2 + ubr.ub.admin.MinSize().Width
	}

	return fyne.Size{
		Width:  width,
		Height: minHeight,
	}
}

func (ubr *userButtonRenderer) Objects() []fyne.CanvasObject {
	return ubr.objects
}

func (ubr *userButtonRenderer) Refresh() {
	ubr.ub.admin.Color = theme.Color(theme.ColorNamePlaceHolder)
	ubr.ub.subtitle.Color = theme.Color(theme.ColorNamePlaceHolder)
	for _, obj := range ubr.Objects() {
		obj.Refresh()
	}
}
