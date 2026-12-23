package clierr

import "unicode/utf8"

// Prefix is text cut to at most max bytes, at the end of a whole character, so
// that shortened text never shows part of one.
func Prefix(text string, max int) string {
	if len(text) <= max {
		return text
	}
	for max > 0 && !utf8.RuneStart(text[max]) {
		max--
	}
	return text[:max]
}
