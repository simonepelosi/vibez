package vibe

import (
	"slices"
	"strings"
	"testing"
)

func TestAgent_InternalHelpersAndEdgeCases(t *testing.T) {
	// isUnsafeRune: C0/DEL/C1, BiDi isolates, BiDi marks, non-printable non-space, ZWNJ/ZWJ, safe rune.
	unsafeRunes := []rune{
		0x00, 0x1f, 0x7f, 0x80, 0x9f,
		0x202a, 0x202e,
		0x2066, 0x2069,
		0x200e, 0x200f, 0x061c,
		0x200b, // zero-width space: !unicode.IsPrint && != ' '
	}
	for _, r := range unsafeRunes {
		if !isUnsafeRune(r) {
			t.Errorf("isUnsafeRune(%U) = false, want true", r)
		}
	}
	for _, r := range []rune{'a', ' ', '\u200c', '\u200d'} {
		if isUnsafeRune(r) {
			t.Errorf("isUnsafeRune(%U) = true, want false", r)
		}
	}

	// sanitizeVibeText:
	// 1. Mid-rune byte cut at maxVibeInputBytes (512): "a" + 4-byte emojis straddle byte 512.
	straddling := "a" + strings.Repeat("🎸", 200)
	gotCut := sanitizeVibeText(straddling)
	if !strings.HasPrefix(gotCut, "a🎸") {
		t.Errorf("sanitizeVibeText(straddling) = %q, want prefix a🎸", gotCut)
	}
	// 2. Truncated UTF-8 sequence (\xc3 alone and \xc3a) survives ansi.Strip and hits RuneError && size==1.
	if got := sanitizeVibeText("hi\xc3there\xc3"); got != "hithere" {
		t.Errorf("sanitizeVibeText(truncated utf8) = %q, want %q", got, "hithere")
	}
	// 3. BiDi isolate + non-printable rune stripped via sanitizeVibeText.
	if got := sanitizeVibeText("lo\u2066fi\u200b\u200e"); got != "lofi" {
		t.Errorf("sanitizeVibeText(bidi/zwsp) = %q, want %q", got, "lofi")
	}

	// isNegationBridgeToken false branch and isClauseBreakWord true branch.
	if isNegationBridgeToken("banana") {
		t.Error("isNegationBridgeToken(banana) = true, want false")
	}
	for _, w := range []string{"but", "instead", "rather"} {
		if !isClauseBreakWord(w) {
			t.Errorf("isClauseBreakWord(%q) = false, want true", w)
		}
	}

	// splitClauses: apostrophe-only token (w == ""), clause break with non-empty & empty current clause.
	clauses := splitClauses("''' but sad instead, rather happy")
	if len(clauses) != 2 || !slices.Equal(clauses[0], []string{"sad"}) || !slices.Equal(clauses[1], []string{"happy"}) {
		t.Errorf("splitClauses = %v, want [[sad] [happy]]", clauses)
	}

	// stemCandidates: -ches/-shes/-xes/-zes/-sses branch.
	if cands := stemCandidates("misses"); !slices.Contains(cands, "miss") {
		t.Errorf("stemCandidates(misses) = %v, want miss", cands)
	}
	if cands := stemCandidates("coaches"); !slices.Contains(cands, "coach") {
		t.Errorf("stemCandidates(coaches) = %v, want coach", cands)
	}

	// scoreRule: empty clause skipped + stemmed multi-word phrase ("road trips" -> "road trip").
	var sunsetRule *rule
	for i := range rules {
		if rules[i].mood == "nostalgic" {
			sunsetRule = &rules[i]
			break
		}
	}
	if sunsetRule == nil {
		t.Fatal("missing nostalgic rule")
	}
	if s := scoreRule(sunsetRule, [][]string{{}, {"road", "trips"}}); s <= 0 {
		t.Errorf("scoreRule(stemmed phrase 'road trips') = %d, want > 0", s)
	}
	if s := scoreRule(&rule{keywords: []string{"relax beats"}}, [][]string{{"relaxation", "beats"}}); s <= 0 {
		t.Errorf("scoreRule(stemmed multi-word keyword) = %d, want > 0", s)
	}

	// scoreRule: negated single-word keyword is skipped.
	if s := scoreRule(&rule{keywords: []string{"sad"}}, [][]string{{"not", "sad"}}); s != 0 {
		t.Errorf("scoreRule(negated keyword) = %d, want 0", s)
	}

	// ToSearchQuery edge cases.
	a := &KeywordAgent{}
	if got := a.ToSearchQuery(&Vibe{Mood: "unknown", Keywords: []string{"dream", "pop"}}); got != "dream pop" {
		t.Errorf("ToSearchQuery(unknown keywords) = %q, want %q", got, "dream pop")
	}
	if got := a.ToSearchQuery(&Vibe{Mood: "unknown"}); got != "" {
		t.Errorf("ToSearchQuery(unknown empty) = %q, want empty", got)
	}
	if got := a.ToSearchQuery(&Vibe{Mood: "chill", Genres: []string{"\x1b[31m"}}); got != "chill" {
		t.Errorf("ToSearchQuery(empty sanitized genre) = %q, want chill", got)
	}
	if got := a.ToSearchQuery(&Vibe{Mood: "", Genres: []string{"jazz"}}); got != "jazz" {
		t.Errorf("ToSearchQuery(empty mood) = %q, want jazz", got)
	}

	// ToSearchQueries edge cases.
	if qs := a.ToSearchQueries(&Vibe{Mood: "unknown", Query: "shoegaze"}); !slices.Equal(qs, []string{"shoegaze"}) {
		t.Errorf("ToSearchQueries(unknown query only) = %v, want [shoegaze]", qs)
	}
	if qs := a.ToSearchQueries(&Vibe{Mood: "   ", Genres: nil}); len(qs) != 0 {
		t.Errorf("ToSearchQueries(empty mood, no genres) = %v, want empty", qs)
	}
	// Non-exact genre slice matching first genre fallback (mood="happy", genres[0]="pop").
	qs := a.ToSearchQueries(&Vibe{Mood: "happy", Genres: []string{"pop", "custom-extra"}})
	if !slices.Contains(qs, "pop") || !slices.Contains(qs, "custom-extra") || len(qs) <= 2 {
		t.Errorf("ToSearchQueries(first-genre fallback) = %v, want pop + custom-extra + rule terms", qs)
	}
}
