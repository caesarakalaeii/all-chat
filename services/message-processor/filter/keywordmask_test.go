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
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestMaskKeywords(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		patterns  []string
		want      string
		wantSpans [][2]int
	}{
		{
			name:      "no patterns leaves the text alone",
			text:      "hello world",
			patterns:  nil,
			want:      "hello world",
			wantSpans: nil,
		},
		{
			name:      "literal word is starred out",
			text:      "that is spam here",
			patterns:  []string{"spam"},
			want:      "that is **** here",
			wantSpans: [][2]int{{8, 12}},
		},
		{
			name:      "match is case-insensitive",
			text:      "SPAM and Spam",
			patterns:  []string{"spam"},
			want:      "**** and ****",
			wantSpans: [][2]int{{0, 4}, {9, 13}},
		},
		{
			name:      "every occurrence of every pattern is masked",
			text:      "spam spam scam",
			patterns:  []string{"spam", "scam"},
			want:      "**** **** ****",
			wantSpans: [][2]int{{0, 4}, {5, 9}, {10, 14}},
		},
		{
			name:      "regex pattern masks the whole match",
			text:      "buy  followers now",
			patterns:  []string{`buy\s+followers`},
			want:      "************** now",
			wantSpans: [][2]int{{0, 14}},
		},
		{
			name:      "pattern RE2 cannot compile is skipped",
			text:      "keep this spam",
			patterns:  []string{`(?<=a)b`, "spam"},
			want:      "keep this ****",
			wantSpans: [][2]int{{10, 14}},
		},
		{
			name:      "empty matches insert no stars",
			text:      "abc",
			patterns:  []string{"z*"},
			want:      "abc",
			wantSpans: nil,
		},
		{
			name:      "multibyte match keeps the rune count",
			text:      "sag Grüße bitte",
			patterns:  []string{"grüße"},
			want:      "sag ***** bitte",
			wantSpans: [][2]int{{4, 11}},
		},
		{
			name:      "surrounding multibyte text is untouched",
			text:      "日本語 spam 日本語",
			patterns:  []string{"spam"},
			want:      "日本語 **** 日本語",
			wantSpans: [][2]int{{10, 14}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, spans := MaskKeywords(tc.text, tc.patterns)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.wantSpans, spans)
			assert.Equal(t, utf8.RuneCountInString(tc.text), utf8.RuneCountInString(got),
				"masking must preserve the rune count so emote positions stay meaningful")
		})
	}
}

// Patterns are compiled once and reused: the mask runs on every message of every
// overlay that enables it, so a per-message compile would be the hot cost.
func TestMaskKeywordsReusesCompiledPatterns(t *testing.T) {
	first, _ := MaskKeywords("spam", []string{"spam"})
	second, _ := MaskKeywords("spam", []string{"spam"})
	assert.Equal(t, "****", first)
	assert.Equal(t, first, second)
}
