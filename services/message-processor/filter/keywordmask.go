// This file is part of All-Chat.
// Copyright (C) 2026 caesarakalaeii
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.

package filter

import (
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// maskedPatterns caches the compiled form of every blocked-keyword pattern seen so
// far, keyed by the pattern string. Masking runs on every message of every overlay
// that turns it on, and the keyword list changes only when a streamer edits it, so
// compiling per message would be pure waste. A failed compile is cached as a nil
// entry so a bad pattern is not re-parsed on every message either.
var maskedPatterns sync.Map // string -> *regexp.Regexp (nil when the pattern does not compile)

// MaskKeywords replaces every match of every pattern in text with one '*' per rune
// of the matched text, and returns the masked text together with the byte spans it
// starred out, in ascending order.
//
// Patterns are the overlay's filter_settings.banned_words: case-insensitive regexes
// where a literal string is a valid pattern. A pattern RE2 cannot compile is skipped
// silently, matching what the browser does with a regex it rejects
// (frontend/src/lib/utils/filterMessage.ts) — JS regex and RE2 are different
// languages, so a lookaround pattern simply does not mask here.
//
// One '*' per rune keeps the rune count of the text unchanged, so an emote range
// after a mask still points at the same characters. Spans are byte offsets, the unit
// the emote enricher writes into Emote.Positions, so the caller can compare them
// directly; for a multibyte match the masked text is shorter in bytes, which is why
// callers must drop emotes overlapping a span rather than shift them.
func MaskKeywords(text string, patterns []string) (string, [][2]int) {
	if text == "" || len(patterns) == 0 {
		return text, nil
	}

	var spans [][2]int
	for _, pattern := range patterns {
		re := compilePattern(pattern)
		if re == nil {
			continue
		}
		for _, match := range re.FindAllStringIndex(text, -1) {
			// An empty match (pattern "z*") selects no characters: starring it out
			// would insert stars the text never had.
			if match[0] == match[1] {
				continue
			}
			spans = append(spans, [2]int{match[0], match[1]})
		}
	}
	if len(spans) == 0 {
		return text, nil
	}

	spans = mergeSpans(spans)

	var masked strings.Builder
	masked.Grow(len(text))
	cursor := 0
	for _, span := range spans {
		masked.WriteString(text[cursor:span[0]])
		masked.WriteString(strings.Repeat("*", utf8.RuneCountInString(text[span[0]:span[1]])))
		cursor = span[1]
	}
	masked.WriteString(text[cursor:])
	return masked.String(), spans
}

// compilePattern returns the cached case-insensitive compilation of pattern, or nil
// if RE2 rejects it.
func compilePattern(pattern string) *regexp.Regexp {
	if cached, ok := maskedPatterns.Load(pattern); ok {
		re, _ := cached.(*regexp.Regexp)
		return re
	}
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		maskedPatterns.Store(pattern, (*regexp.Regexp)(nil))
		return nil
	}
	maskedPatterns.Store(pattern, re)
	return re
}

// mergeSpans sorts spans by start offset and coalesces the overlapping ones, so two
// patterns that both match the same text produce one run of stars rather than two
// overlapping writes.
func mergeSpans(spans [][2]int) [][2]int {
	sort.Slice(spans, func(i, j int) bool {
		if spans[i][0] != spans[j][0] {
			return spans[i][0] < spans[j][0]
		}
		return spans[i][1] < spans[j][1]
	})

	merged := spans[:1]
	for _, span := range spans[1:] {
		last := &merged[len(merged)-1]
		if span[0] <= last[1] {
			if span[1] > last[1] {
				last[1] = span[1]
			}
			continue
		}
		merged = append(merged, span)
	}
	return merged
}
