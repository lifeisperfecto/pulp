package pulp

import (
	"strings"
	"unicode/utf8"
)

func fuzzySearch(text, searchTerm string) bool {
	searchTerm = strings.ToUpper(searchTerm)
	text = strings.ToUpper(text)

	for _, letter := range searchTerm {
		if letter == ' ' {
			continue
		}
		i := strings.IndexRune(text, letter)
		if i < 0 {
			return false
		}
		text = text[i+utf8.RuneLen(letter):]
	}
	return true
}
