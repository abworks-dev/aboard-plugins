package main

func countRunes(text string) int {
	count := 0
	for range text {
		count++
	}
	return count
}
