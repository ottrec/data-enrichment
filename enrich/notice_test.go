package enrich

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// noticeLines runs a special hours block of the test facility (no schedule
// groups, anchor 2026-08-01) through the walk and renders each notice on one
// line: effects, scope level, dates, time, date text, markers.
func noticeLines(t *testing.T, html string) []string {
	t.Helper()
	fac := testFacility(t, html)
	fc := &facCtx{out: &builder{Stats: map[string]int{}}, fac: fac, anchor: fac.GetSourceDate()}
	fc.processBlock(html, "special_hours", nil)
	var got []string
	for _, r := range fc.recs {
		if r.kind != "notice" {
			continue
		}
		var parts []string
		e := r.n.Effects
		for _, f := range []struct {
			on   bool
			name string
		}{
			{e.Cancelled, "cancelled"}, {e.Added, "added"}, {e.Closure, "closure"},
			{e.ModifiedHours, "modified-hours"}, {e.SeeSchedule != "", "see-schedule"},
		} {
			if f.on {
				parts = append(parts, f.name)
			}
		}
		parts = append(parts, r.n.Scope.Level)
		if d := r.n.Dates; d != nil {
			for _, x := range d.Dates {
				parts = append(parts, fmt.Sprintf("%d", x/10))
			}
			switch {
			case !d.From.IsZero() && !d.To.IsZero():
				parts = append(parts, fmt.Sprintf("%d-%d", d.From/10, d.To/10))
			case !d.To.IsZero():
				parts = append(parts, fmt.Sprintf("until %d", d.To/10))
			case !d.From.IsZero():
				parts = append(parts, fmt.Sprintf("from %d", d.From/10))
			}
		}
		if tm := r.n.Time; tm != nil {
			parts = append(parts, fmt.Sprintf("%q %d-%d", tm.Text, tm.StartMin, tm.EndMin))
		}
		parts = append(parts, "["+r.n.DateText+"]")
		parts = append(parts, r.n.Ambiguities...)
		got = append(got, fmt.Sprintf("%q: %s", r.n.RawText, strings.Join(parts, " ")))
	}
	return got
}

func checkNoticeLines(t *testing.T, html string, want []string) {
	t.Helper()
	if got := noticeLines(t, html); !slices.Equal(got, want) {
		t.Errorf("%s:\n  %s\nwant:\n  %s", html, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// TestAllProgramsClock pins the clock on an "all programs cancelled"
// sentence. The branch emitted without it, so "All drop-ins cancelled, 9 am
// to noon" cancelled the day. A time-of-day word in the phrase restates the
// clock when there is one (Tom Brown Arena's daily closure, under an
// estimated end) and is an unresolved class when there is none.
func TestAllProgramsClock(t *testing.T) {
	checkNoticeLines(t,
		`<ul><li>Friday, August 7<ul><li>All drop-ins cancelled, 9 am to noon</li></ul></li></ul>`,
		[]string{`"All drop-ins cancelled, 9 am to noon": cancelled facility 20260807 "9 am to noon" 540-720 [Friday, August 7]`})
	checkNoticeLines(t,
		`<ul><li>August 14 until approximately September 1<ul><li>Closed 6 am to 4 pm daily due to maintenance, all daytime programs cancelled</li></ul></li></ul>`,
		[]string{`"Closed 6 am to 4 pm daily due to maintenance, all daytime programs cancelled": cancelled closure facility 20260814-20260901 "6 am to 4 pm" 360-960 [August 14 until approximately September 1] date-end-approximate`})
	checkNoticeLines(t,
		`<ul><li>Friday, August 7<ul><li>All evening programs cancelled</li></ul></li></ul>`,
		[]string{`"All evening programs cancelled": cancelled class 20260807 [Friday, August 7] class-unmatched`})
}

// TestDateBesideStatement pins the notices of a date written as the list
// item before its statement (Carleton Heights, December 2026): the
// statement takes the date, marked. A date with no statement after it is
// the date-only item it was, and under a closure intro it is a closure of
// its own and the leaf after it stays undated.
func TestDateBesideStatement(t *testing.T) {
	checkNoticeLines(t,
		`<ul><li><strong>Friday, August 7 to Sunday, August 9</strong></li><li><span>The facility is closed and all programs cancelled.</span></li></ul>`,
		[]string{`"The facility is closed and all programs cancelled.": cancelled closure facility 20260807-20260809 [Friday, August 7 to Sunday, August 9] date-from-sibling`})
	checkNoticeLines(t,
		`<ul><li>Saturday, August 8</li><li>See Civic Holiday schedule.</li><li>Friday, August 7</li></ul>`,
		[]string{
			`"See Civic Holiday schedule.": see-schedule facility 20260808 [Saturday, August 8] date-from-sibling`,
			`"Friday, August 7": facility 20260807 [Friday, August 7] date-only-item`,
		})
	checkNoticeLines(t,
		`<p>The facility is not available on the following dates:</p><ul><li>Friday, August 7</li><li>The sauna is closed.</li></ul>`,
		[]string{
			`"The facility is not available on the following dates:": closure facility []`,
			`"Friday, August 7": closure facility 20260807 [Friday, August 7]`,
			`"The sauna is closed.": closure amenity []`,
		})
}

// TestEffectFromHeading pins the effect a section heading carries
// (Bernard Grandmaître, "Holiday skates added"): a dated, timed item with
// a subject and no effect of its own takes it, marked; an item without a
// clock, an item with its own effect, and the next section do not.
func TestEffectFromHeading(t *testing.T) {
	checkNoticeLines(t,
		`<h3>Holiday skates added</h3><ul><li>Friday, August 7 and Saturday, August 8<ul><li>Family Skate, 1 to 1:50 pm</li><li>The lobby is open.</li><li>Shinny, 3 to 4 pm, cancelled</li></ul></li></ul>`+
			`<h3>Notice</h3><ul><li>Friday, August 7<ul><li>Family Skate, 5 to 5:50 pm</li></ul></li></ul>`,
		[]string{
			`"Family Skate, 1 to 1:50 pm": added activity 20260807 20260808 "1 to 1:50 pm" 780-830 [Friday, August 7 and Saturday, August 8] effect-from-heading meridiem-inferred`,
			`"The lobby is open.": none 20260807 20260808 [Friday, August 7 and Saturday, August 8] freeform-item`,
			`"Shinny, 3 to 4 pm, cancelled": cancelled none 20260807 20260808 "3 to 4 pm" 900-960 [Friday, August 7 and Saturday, August 8] activity-unmatched meridiem-inferred`,
			`"Family Skate, 5 to 5:50 pm": none 20260807 "5 to 5:50 pm" 1020-1070 [Friday, August 7] freeform-item meridiem-inferred`,
		})
}

// TestSeeHours pins the cross-reference written with "hours" (Kanata
// Leisure's weight and cardio room): a see-schedule like "See Winter Break
// schedule." beside it.
func TestSeeHours(t *testing.T) {
	checkNoticeLines(t,
		`<ul><li>Friday, August 7 to Sunday, August 9<ul><li>Please see the Civic Holiday hours.</li><li>See Civic Holiday schedule.</li></ul></li></ul>`,
		[]string{
			`"Please see the Civic Holiday hours.": see-schedule facility 20260807-20260809 [Friday, August 7 to Sunday, August 9]`,
			`"See Civic Holiday schedule.": see-schedule facility 20260807-20260809 [Friday, August 7 to Sunday, August 9]`,
		})
}

// TestGarbledDateLine pins a line led by a date that did not parse: the
// whole line is unparsed, marked date-garbled, with no dates, in a list, in
// a paragraph and under a date context. The line was read on as a sentence,
// and the garbled date's last words parse by themselves, so the closure was
// dated August 6 alone with no marker. A garbled date written into a
// sentence leaves the notice undated and marked.
func TestGarbledDateLine(t *testing.T) {
	const line = "Tuesday, August 3 to 7 Thursday, August 6: The arena is closed"
	for _, html := range []string{
		`<ul><li>` + line + `</li></ul>`,
		`<p>` + line + `</p>`,
		`<ul><li>Friday, August 14<ul><li>` + line + `</li></ul></li></ul>`,
	} {
		fac := testFacility(t, html)
		fc := &facCtx{out: &builder{Stats: map[string]int{}}, fac: fac, anchor: fac.GetSourceDate()}
		fc.processBlock(html, "special_hours", nil)
		var got []string
		for _, r := range fc.recs {
			if r.n.RawText == line {
				got = append(got, fmt.Sprintf("%s %s dates=%v %v", r.kind, r.reason, r.n.Dates != nil, r.n.Ambiguities))
			}
		}
		if want := []string{"unparsed date-garbled dates=false [date-garbled]"}; !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", html, got, want)
		}
	}
	checkNoticeLines(t,
		`<p>The arena is closed from Tuesday, August 3 to 7 Thursday, August 6.</p>`,
		[]string{`"The arena is closed from Tuesday, August 3 to 7 Thursday, August 6.": closure facility [Tuesday, August 3 to 7] date-garbled`})
}

// TestFacilitySentence pins which sentences are the facility's closure.
// The closure word comes right after the facility and its verb, and an
// opening is a closure only up to a clock: the pattern took any closure or
// opening word later in the sentence, so a facility opening on a date was
// closed that day, and a facility open with its sauna closed was closed.
func TestFacilitySentence(t *testing.T) {
	checkNoticeLines(t,
		`<ul><li>The facility will open on Saturday, August 8.</li></ul>`,
		[]string{`"The facility will open on Saturday, August 8.": none 20260808 [on Saturday, August 8] freeform-item`})
	checkNoticeLines(t,
		`<ul><li>Saturday, August 8<ul>`+
			`<li>The facility will open for the season.</li>`+
			`<li>The facility is open but the sauna is closed.</li>`+
			`<li>The facility parking lot is closed.</li>`+
			`<li>The facility will open at 8 am.</li>`+
			`<li>The facility opens at noon</li>`+
			`<li>The facility is closed.</li>`+
			`<li>The facility will be temporarily closed until 10 am.</li>`+
			`<li>Facility closing at 2 pm and all programs cancelled</li>`+
			`</ul></li></ul>`,
		[]string{
			`"The facility will open for the season.": none 20260808 [Saturday, August 8] freeform-item`,
			`"The facility is open but the sauna is closed.": closure amenity 20260808 [Saturday, August 8]`,
			`"The facility parking lot is closed.": closure none 20260808 [Saturday, August 8] activity-unmatched`,
			`"The facility will open at 8 am.": closure facility 20260808 "will open at 8 am." 0-480 [Saturday, August 8]`,
			`"The facility opens at noon": closure facility 20260808 "opens at noon" 0-720 [Saturday, August 8]`,
			`"The facility is closed.": closure facility 20260808 [Saturday, August 8]`,
			`"The facility will be temporarily closed until 10 am.": closure facility 20260808 "closed until 10 am." 0-600 [Saturday, August 8]`,
			`"Facility closing at 2 pm and all programs cancelled": cancelled closure facility 20260808 "closing at 2 pm" 840-1440 [Saturday, August 8]`,
		})
}

// TestSingleEndedNoReading pins a single-ended time with no reading: a bare
// 12 (noon or midnight), midnight, a 24-hour time. The mention was claimed
// and dropped, so "The facility will close at 12." closed the facility for
// the day; it is marked time-unparsed, as any clock that was not read. The
// same on an end of a date range, where the clock stays in the date's text.
func TestSingleEndedNoReading(t *testing.T) {
	checkNoticeLines(t,
		`<ul><li>Saturday, August 8<ul>`+
			`<li>The facility will close at 12.</li>`+
			`<li>The arena is closed until 12:00.</li>`+
			`<li>The facility closes at midnight.</li>`+
			`<li>The facility will close at 13:00.</li>`+
			`<li>The facility will close at 12:30.</li>`+
			`</ul></li></ul>`,
		[]string{
			`"The facility will close at 12.": closure facility 20260808 [Saturday, August 8] time-unparsed`,
			`"The arena is closed until 12:00.": closure facility 20260808 [Saturday, August 8] time-unparsed`,
			`"The facility closes at midnight.": closure facility 20260808 [Saturday, August 8] time-unparsed`,
			`"The facility will close at 13:00.": closure facility 20260808 [Saturday, August 8] time-unparsed`,
			`"The facility will close at 12:30.": closure facility 20260808 "will close at 12:30" 30-1440 [Saturday, August 8] meridiem-ambiguous`,
		})
	checkNoticeLines(t,
		`<p>The arena is closed until Monday, August 10 at midnight.</p>`,
		[]string{`"The arena is closed until Monday, August 10 at midnight.": closure facility until 20260810 [until Monday, August 10 at midnight] time-unparsed`})
	checkNoticeLines(t,
		`<p>The arena is closed until Monday, August 10 at 4 pm.</p>`,
		[]string{
			`"The arena is closed until Monday, August 10 at 4 pm.": closure facility until 20260809 [until Monday, August 10 at 4 pm]`,
			`"The arena is closed until Monday, August 10 at 4 pm.": closure facility 20260810 "at 4 pm" 0-960 [until Monday, August 10 at 4 pm]`,
		})
}

// TestEmbeddedRangeInverted pins a range written into a sentence whose
// ends resolve the wrong way round. "between November 3 and February 1"
// is read as two dates, each taking the year nearest the anchor: on August
// 1 both are 2026, a range from November back to February, which applies
// on no day, so the closure warned nowhere. It has no dates now and is
// marked date-range-invalid. A range in order is unchanged.
func TestEmbeddedRangeInverted(t *testing.T) {
	checkNoticeLines(t,
		`<p>The arena is closed between November 3 and February 1.</p>`,
		[]string{`"The arena is closed between November 3 and February 1.": closure facility [between November 3 and February 1] date-range-invalid`})
	checkNoticeLines(t,
		`<p>The arena is closed between December 20 and January 5.</p>`,
		[]string{`"The arena is closed between December 20 and January 5.": closure facility 20261220-20270105 [between December 20 and January 5]`})
	checkNoticeLines(t,
		`<p>The arena is closed between August 3 and August 20.</p>`,
		[]string{`"The arena is closed between August 3 and August 20.": closure facility 20260803-20260820 [between August 3 and August 20]`})
}

// TestStatementBeforeClosure pins a sentence with an effect word before its
// closure word: two statements, which the closure rule read as a subject
// and "is closed". "Public skating is cancelled while the arena is closed."
// was the closure of an amenity named for the whole first statement, with
// no cancellation: the notice tier, for a cancellation. It is unparsed,
// which always warns. A closure followed by a cancellation is the closure
// rule's own form and is unchanged.
func TestStatementBeforeClosure(t *testing.T) {
	for _, s := range []string{
		"Public skating is cancelled while the arena is closed.",
		"Public skating cancelled, arena closed",
		"A skate was added while the arena is closed.",
	} {
		html := `<ul><li>Saturday, August 8<ul><li>` + s + `</li></ul></li></ul>`
		fac := testFacility(t, html)
		fc := &facCtx{out: &builder{Stats: map[string]int{}}, fac: fac, anchor: fac.GetSourceDate()}
		fc.processBlock(html, "special_hours", nil)
		var got []string
		for _, r := range fc.recs {
			if r.n.RawText == s {
				got = append(got, r.kind+" "+r.reason)
			}
		}
		if want := []string{"unparsed freeform"}; !slices.Equal(got, want) {
			t.Errorf("%q: got %q, want %q", s, got, want)
		}
	}
	checkNoticeLines(t,
		`<ul><li>Saturday, August 8<ul><li>The arena is closed and all programs are cancelled.</li></ul></li></ul>`,
		[]string{`"The arena is closed and all programs are cancelled.": cancelled closure facility 20260808 [Saturday, August 8]`})
}

// TestDateLinesInOneItem pins the dates of an <li> written as several date
// lines, each over its items. Only the first line of an <li> was a date
// context: "Sunday, August 9" was a date with nothing said about it, and
// the cancellation after it was dated Saturday. Date lines in a row date
// the lines after them together, and date lines with nothing after them
// are dates of their own, the first one included.
func TestDateLinesInOneItem(t *testing.T) {
	checkNoticeLines(t,
		`<ul><li>Saturday, August 8<br>Public skating cancelled<br>Sunday, August 9<br>Family skating cancelled</li></ul>`,
		[]string{
			`"Public skating cancelled": cancelled none 20260808 [Saturday, August 8] activity-unmatched`,
			`"Family skating cancelled": cancelled none 20260809 [Sunday, August 9] activity-unmatched`,
		})
	checkNoticeLines(t,
		`<ul><li>Saturday, August 8<br>Sunday, August 9<br>The arena is closed</li></ul>`,
		[]string{`"The arena is closed": closure facility 20260808 20260809 [Saturday, August 8 Sunday, August 9]`})
	checkNoticeLines(t,
		`<ul><li>The arena is closed:<ul><li>Friday, August 7<br>9 am to noon<br>Saturday, August 8<br>1 to 3 pm</li></ul></li></ul>`,
		[]string{
			`"The arena is closed:\n9 am to noon": closure facility 20260807 "9 am to noon" 540-720 [Friday, August 7]`,
			`"The arena is closed:\n1 to 3 pm": closure facility 20260808 "1 to 3 pm" 780-900 [Saturday, August 8] meridiem-inferred`,
		})
	checkNoticeLines(t,
		`<p>The facility is not available on the following dates:</p><ul><li>Friday, August 7<br>Saturday, August 8</li></ul>`,
		[]string{
			`"The facility is not available on the following dates:": closure facility []`,
			`"Friday, August 7": closure facility 20260807 [Friday, August 7]`,
			`"Saturday, August 8": closure facility 20260808 [Saturday, August 8]`,
		})
}
