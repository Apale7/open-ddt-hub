//go:build windows

package shell

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"runtime"
	"strconv"
	"unsafe"
)

var procCreateTaskbarIcon = modUser32.NewProc("CreateIconFromResourceEx")

// newTaskbarGameIcon returns an owned HICON. The caller must destroy it after
// all windows using it have been destroyed or assigned replacement icons.
func newTaskbarGameIcon(number int, size int) uintptr {
	if size < 1 || size > 256 {
		return 0
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, renderTaskbarGameIcon(number, size)); err != nil {
		return 0
	}
	data := encoded.Bytes()
	icon, _, _ := procCreateTaskbarIcon.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 1, 0x00030000, uintptr(size), uintptr(size), 0)
	runtime.KeepAlive(data)
	return icon
}

var taskbarGameColors = [...]color.NRGBA{
	{R: 48, G: 91, B: 209, A: 255},
	{R: 112, G: 72, B: 211, A: 255},
	{R: 0, G: 135, B: 133, A: 255},
	{R: 202, G: 82, B: 92, A: 255},
	{R: 190, G: 116, B: 20, A: 255},
	{R: 62, G: 125, B: 66, A: 255},
	{R: 170, G: 65, B: 150, A: 255},
	{R: 36, G: 119, B: 177, A: 255},
}

// Each digit is a compact 3 by 5 bitmap, legible at taskbar icon sizes.
var taskbarDigit = [...]uint16{
	0b111101101101111, 0b010110010010111, 0b111001111100111,
	0b111001111001111, 0b101101111001001, 0b111100111001111,
	0b111100111101111, 0b111001010010010, 0b111101111101111,
	0b111101111001111,
}

func taskbarRoundedRect(x, y, left, top, right, bottom, radius float64) bool {
	if x < left || x >= right || y < top || y >= bottom {
		return false
	}
	cx := math.Max(left+radius, math.Min(x, right-radius))
	cy := math.Max(top+radius, math.Min(y, bottom-radius))
	return (x-cx)*(x-cx)+(y-cy)*(y-cy) <= radius*radius
}

func taskbarCircle(x, y, cx, cy, radius float64) bool {
	return (x-cx)*(x-cx)+(y-cy)*(y-cy) <= radius*radius
}

func taskbarDigitPixel(number string, x, y float64) bool {
	// Large indexes are fitted into the same badge. The taskbar tooltip also
	// contains the group name when the number is too small to read easily.
	scale := math.Min(3, 19/float64(len(number)*4-1))
	left, top := 50-float64(len(number)*4-1)*scale/2, 50-5*scale/2
	col, row := int(math.Floor((x-left)/scale)), int(math.Floor((y-top)/scale))
	if x < left || y < top || row < 0 || row >= 5 || col < 0 {
		return false
	}
	i, col := col/4, col%4
	if i >= len(number) || col >= 3 {
		return false
	}
	return taskbarDigit[number[i]-'0']&(1<<uint(14-row*3-col)) != 0
}

// renderTaskbarGameIcon draws directly at the requested output size with four
// samples per axis. The icon is generated only when a group is created.
func renderTaskbarGameIcon(number int, size int) *image.NRGBA {
	if size < 1 {
		return image.NewNRGBA(image.Rect(0, 0, 0, 0))
	}
	if number < 0 {
		number = 0
	}
	base := taskbarGameColors[number%len(taskbarGameColors)]
	pad := color.NRGBA{R: 248, G: 250, B: 255, A: 255}
	ink := color.NRGBA{R: 34, G: 48, B: 96, A: 255}
	accent := color.NRGBA{R: 255, G: 197, B: 84, A: 255}
	badge := color.NRGBA{R: 24, G: 32, B: 61, A: 255}
	digits := strconv.Itoa(number)
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const samples = 4
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var red, green, blue, alpha uint32
			for sy := 0; sy < samples; sy++ {
				for sx := 0; sx < samples; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/samples) * 64 / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/samples) * 64 / float64(size)
					var c color.NRGBA
					if taskbarRoundedRect(x, y, 2, 2, 62, 62, 14) {
						c = base
					}
					// Rounded controller body with two low grips.
					if taskbarRoundedRect(x, y, 10, 20, 54, 44, 10) ||
						taskbarRoundedRect(x, y, 9, 28, 23, 50, 7) ||
						taskbarRoundedRect(x, y, 41, 28, 55, 50, 7) {
						c = pad
					}
					if (x >= 20 && x < 24 && y >= 27 && y < 39) || (x >= 16 && x < 28 && y >= 31 && y < 35) ||
						taskbarCircle(x, y, 42, 29, 2.5) || taskbarCircle(x, y, 46, 34, 2.5) {
						c = ink
					}
					if taskbarCircle(x, y, 39, 35, 2.5) || taskbarCircle(x, y, 43, 40, 2.5) {
						c = accent
					}
					if number > 0 && taskbarCircle(x, y, 50, 50, 13) {
						c = badge
						if taskbarDigitPixel(digits, x, y) {
							c = pad
						}
					}
					red += uint32(c.R) * uint32(c.A)
					green += uint32(c.G) * uint32(c.A)
					blue += uint32(c.B) * uint32(c.A)
					alpha += uint32(c.A)
				}
			}
			if alpha != 0 {
				img.SetNRGBA(px, py, color.NRGBA{R: uint8(red / alpha), G: uint8(green / alpha), B: uint8(blue / alpha), A: uint8(alpha / (samples * samples))})
			}
		}
	}
	return img
}
