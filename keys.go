package main

// pcScan is a physical key as a PC set-1 scancode, the wire format for keys in
// screen sharing. Extended keys (E0 prefix) have pcExtended set.
type pcScan uint16

const pcExtended pcScan = 0x100

// keyScan names keys by their US-layout physical position, as set-1 scancodes.
var keyScan = map[string]pcScan{
	"esc": 0x01, "escape": 0x01, "1": 0x02, "2": 0x03, "3": 0x04, "4": 0x05, "5": 0x06,
	"6": 0x07, "7": 0x08, "8": 0x09, "9": 0x0A, "0": 0x0B, "-": 0x0C, "minus": 0x0C,
	"=": 0x0D, "equal": 0x0D, "backspace": 0x0E, "tab": 0x0F,
	"q": 0x10, "w": 0x11, "e": 0x12, "r": 0x13, "t": 0x14, "y": 0x15, "u": 0x16, "i": 0x17,
	"o": 0x18, "p": 0x19, "[": 0x1A, "]": 0x1B, "enter": 0x1C, "return": 0x1C,
	"ctrl": 0x1D, "control": 0x1D, "a": 0x1E, "s": 0x1F, "d": 0x20, "f": 0x21, "g": 0x22,
	"h": 0x23, "j": 0x24, "k": 0x25, "l": 0x26, ";": 0x27, "'": 0x28, "`": 0x29,
	"shift": 0x2A, "\\": 0x2B, "z": 0x2C, "x": 0x2D, "c": 0x2E, "v": 0x2F, "b": 0x30,
	"n": 0x31, "m": 0x32, ",": 0x33, ".": 0x34, "/": 0x35, "rshift": 0x36,
	"alt": 0x38, "option": 0x38, "space": 0x39, "capslock": 0x3A,
	"f1": 0x3B, "f2": 0x3C, "f3": 0x3D, "f4": 0x3E, "f5": 0x3F, "f6": 0x40, "f7": 0x41,
	"f8": 0x42, "f9": 0x43, "f10": 0x44, "f11": 0x57, "f12": 0x58,
	"num7": 0x47, "num8": 0x48, "num9": 0x49, "num-": 0x4A, "num4": 0x4B, "num5": 0x4C,
	"num6": 0x4D, "num+": 0x4E, "num1": 0x4F, "num2": 0x50, "num3": 0x51, "num0": 0x52,
	"num.": 0x53, "num*": 0x37, "numenter": 0x11C, "num/": 0x135,
	"rctrl": 0x11D, "ralt": 0x138, "home": 0x147, "up": 0x148, "pageup": 0x149,
	"left": 0x14B, "right": 0x14D, "end": 0x14F, "down": 0x150, "pagedown": 0x151,
	"insert": 0x152, "delete": 0x153, "win": 0x15B, "cmd": 0x15B, "command": 0x15B,
}

// shiftedUS is the unshifted key for each shifted US-layout character.
var shiftedUS = map[rune]string{
	'!': "1", '@': "2", '#': "3", '$': "4", '%': "5", '^': "6", '&': "7", '*': "8",
	'(': "9", ')': "0", '_': "-", '+': "=", '{': "[", '}': "]", ':': ";", '"': "'",
	'~': "`", '|': "\\", '<': ",", '>': ".", '?': "/",
}

// runeKey is the key and shift state that types r on a US layout.
func runeKey(r rune) (name string, shift bool, ok bool) {
	switch {
	case r == ' ':
		return "space", false, true
	case r == '\n':
		return "enter", false, true
	case r == '\t':
		return "tab", false, true
	case r >= 'A' && r <= 'Z':
		return string(r + 'a' - 'A'), true, true
	}
	if k, ok := shiftedUS[r]; ok {
		return k, true, true
	}
	_, ok = keyScan[string(r)]
	return string(r), false, ok
}
