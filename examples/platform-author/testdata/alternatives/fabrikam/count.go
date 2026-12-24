package main

import "unicode/utf8"

func countRunes(text string) int {
	count := 0
	for len(text) > 0 {
		_, width := utf8.DecodeRuneInString(text)
		text = text[width:]
		count++
	}
	return count
}
