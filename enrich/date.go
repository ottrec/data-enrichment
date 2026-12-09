package enrich

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ottrec/website/pkg/ottrecidx"
)

// Ambiguity markers for date resolution.
const (
	ambDateUnparsed     = "date-unparsed"         // date-like text that didn't parse
	ambDateGarbled      = "date-garbled"          // parsed partially with date-like leftovers
	ambWeekdayMismatch  = "weekday-mismatch"      // written weekday agrees with no candidate year
	ambYearUnconfirmed  = "date-year-unconfirmed" // no weekday to confirm and far from the anchor
	ambYearAmbiguous    = "date-year-ambiguous"   // multiple candidate years fit
	ambDateRangeInvalid = "date-range-invalid"    // range didn't resolve to from<=to
)

// dateSpec is a resolved date expression. Zero values mean the corresponding
// form was absent.
type dateSpec struct {
	Dates     []time.Time    // enumerated single dates (also used for one date)
	From, To  time.Time      // range
	OpenEnded bool           // "until further notice"-style open end
	Weekdays  []time.Weekday // weekday-only patterns ("Monday to Friday")
	// the clocks written on the ends of a range ("between Thursday, May 21
	// at 5 pm and Friday, May 22 at 5:30 pm", "until Monday, September 21
	// at 4 pm"): the range runs from StartClock on From to EndClock on To.
	// pieces() reads them.
	StartClock, EndClock *clockMention
	Raw                  string
	Ambig                []string
}

// wholeDays reports whether the spec is enumerated dates and nothing else:
// no range, no open end, no clock on an end. A clock written beside such a
// date bounds each of its days ("closed on Thursday, October 15 until 3 pm").
func (d *dateSpec) wholeDays() bool {
	return len(d.Dates) > 0 && d.From.IsZero() && d.To.IsZero() && !d.OpenEnded &&
		len(d.Weekdays) == 0 && d.StartClock == nil && d.EndClock == nil
}

// piece is one notice a range with a clock on an end makes: its dates and
// the clock that bounds them, nil for the days between.
type piece struct {
	spec   dateSpec
	clocks []clockMention
}

// pieces splits a range with a clock on an end into the notices it makes:
// the start day from its clock (open-end), the days between whole, and the
// end day until its clock (open-start); a one-sided range keeps its open
// side. nil when no end has a clock, and for a same-day range, whose
// clocks then stay out of the reading (a day closed from 5 pm and until
// 5:30 pm would strike the whole day).
func (d *dateSpec) pieces() []piece {
	if d.StartClock == nil && d.EndClock == nil {
		return nil
	}
	if !d.From.IsZero() && !d.To.IsZero() && !d.From.Before(d.To) {
		return nil
	}
	base := *d
	base.StartClock, base.EndClock = nil, nil
	day := func(t time.Time) dateSpec {
		p := base
		p.Dates, p.From, p.To, p.OpenEnded = []time.Time{t}, time.Time{}, time.Time{}, false
		return p
	}
	var out []piece
	mid := base
	if d.StartClock != nil {
		out = append(out, piece{day(d.From), []clockMention{*d.StartClock}})
		mid.From = d.From.AddDate(0, 0, 1)
	}
	if d.EndClock != nil {
		mid.To = d.To.AddDate(0, 0, -1)
	}
	if mid.From.IsZero() || mid.To.IsZero() || !mid.To.Before(mid.From) {
		out = append(out, piece{spec: mid})
	}
	if d.EndClock != nil {
		out = append(out, piece{day(d.To), []clockMention{*d.EndClock}})
	}
	return out
}

func (d dateSpec) empty() bool {
	return len(d.Dates) == 0 && d.From.IsZero() && d.To.IsZero() && !d.OpenEnded && len(d.Weekdays) == 0
}

// allDates enumerates the concrete dates the spec covers, up to max days for
// ranges (nil beyond that, or for open/weekday-only specs).
func (d dateSpec) allDates(max int) []time.Time {
	if len(d.Dates) > 0 {
		return d.Dates
	}
	if !d.From.IsZero() && !d.To.IsZero() {
		// stepped by calendar day: the days of a range are not 24 hours
		// each, and a count of hours loses the last day of a range across
		// the start of daylight saving time
		var out []time.Time
		for t := d.From; !t.After(d.To); t = t.AddDate(0, 0, 1) {
			if len(out) == max {
				return nil
			}
			out = append(out, t)
		}
		return out
	}
	return nil
}

// maxEnumDays bounds date enumeration. A longer range is not a schedule
// change, and the schedules' own ranges bound the sessions anyway.
const maxEnumDays = 366

// days enumerates the dates the spec selects: its dates, or its range up to
// maxEnumDays, kept to its weekdays when it has both ("August 3 to 16,
// Mondays").
func (d dateSpec) days() []time.Time {
	out := d.allDates(maxEnumDays)
	if len(d.Weekdays) == 0 || len(out) == 0 {
		return out
	}
	return slices.DeleteFunc(slices.Clone(out), func(t time.Time) bool {
		return !slices.Contains(d.Weekdays, t.Weekday())
	})
}

var weekdayNames = map[string]time.Weekday{
	"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday,
	"wednesday": time.Wednesday, "thursday": time.Thursday,
	"friday": time.Friday, "saturday": time.Saturday,
}

var monthNames = map[string]time.Month{
	"january": time.January, "february": time.February, "march": time.March,
	"april": time.April, "may": time.May, "june": time.June, "july": time.July,
	"august": time.August, "september": time.September, "october": time.October,
	"november": time.November, "december": time.December,
}

var wordRe = regexp.MustCompile(`\S+`)

// holidayTerms mark a leading Title Case phrase as a holiday label ("Civic
// Holiday", "Canada Day", "Christmas Eve"): a generic marker (holiday/eve/day)
// or a specific holiday name. Weekday names are deliberately absent, so a bare
// "Monday, ..." is never treated as a label. Ambiguous activity words (e.g.
// "family") are left out; Family Day is caught by the generic "day" instead.
var holidayTerms = map[string]bool{
	"holiday": true, "eve": true, "day": true,
	"civic": true, "canada": true, "victoria": true, "christmas": true,
	"thanksgiving": true, "remembrance": true, "labour": true, "labor": true,
	"boxing": true, "easter": true, "good": true, "new": true,
	"year": true, "years": true,
}

// stripHolidayLabel removes a leading holiday label of the form "<Title Case
// words>, <date>" ("Civic Holiday, Monday, August 3"), returning the remainder
// starting at the date. The leading run must be Title Case, stop at the first
// date token (weekday/month/number), and contain a holidayTerm. The caller
// only keeps the result when a single date parses from what follows, so a
// non-holiday capitalized lead that slips through can't misfire.
func stripHolidayLabel(s string) (string, bool) {
	hasTerm := false
	end := -1
	for _, loc := range wordRe.FindAllStringIndex(s, -1) {
		w := s[loc[0]:loc[1]]
		lw := strings.Trim(strings.ToLower(w), ",.;:!()'")
		if lw == "" {
			continue // punctuation-only
		}
		if _, isWd := weekdayNames[strings.TrimSuffix(lw, "s")]; isWd {
			break
		}
		if _, isMon := monthNames[lw]; isMon {
			break
		}
		if _, err := strconv.Atoi(lw); err == nil {
			break
		}
		if r := []rune(w); len(r) == 0 || !unicode.IsUpper(r[0]) {
			return "", false // label words must be Title Case
		}
		if holidayTerms[strings.TrimSuffix(lw, "'s")] {
			hasTerm = true
		}
		end = loc[1]
	}
	if !hasTerm || end < 0 {
		return "", false
	}
	return strings.TrimLeft(s[end:], " ,.;:"), true
}

// partialDate is a parsed but unresolved date mention.
type partialDate struct {
	wd    *time.Weekday
	month time.Month // 0 if inherited
	day   int
	year  int // 0 if unspecified
}

type dateParser struct {
	words  []string // folded words, trailing punctuation trimmed
	starts []int    // byte offset of each word in the original text
	ends   []int    // byte offset of the end of each word as written, punctuation included
	src    string
}

// dateWordRe splits the text into the date parser's words. A comma ends a
// word wherever it is written, with or without a space after it: "December
// 23,1:30 to 8:15 pm" is the day and a clock, and "January 2,11 am" is not
// the word "2,11".
var dateWordRe = regexp.MustCompile(`[^\s,]+,*|,+`)

func newDateParser(s string) *dateParser {
	p := &dateParser{src: s}
	for _, loc := range dateWordRe.FindAllStringIndex(s, -1) {
		w := strings.ToLower(s[loc[0]:loc[1]])
		w = strings.Trim(w, ",.;:!()")
		if w == "" {
			continue // punctuation-only word ("Wednesday , November 26")
		}
		p.words = append(p.words, w)
		p.starts = append(p.starts, loc[0])
		p.ends = append(p.ends, loc[1])
	}
	return p
}

// rest returns the source text from word i on.
func (p *dateParser) rest(i int) string {
	if i >= len(p.words) {
		return ""
	}
	return strings.TrimLeft(strings.Trim(p.src[p.starts[i]:], " ,.;:"), " ")
}

// commaAfter reports whether word i is written with a trailing comma
// ("October 1, 2, 3"), which is what separates an enumerated day from a
// clock hour that happens to follow a date ("October 12, 7 am to 4 pm").
func (p *dateParser) commaAfter(i int) bool {
	if i >= len(p.words) {
		return false
	}
	return strings.HasSuffix(p.src[p.starts[i]:p.ends[i]], ",")
}

// clockAfterAnd reports whether word i starts an "and N <clock>" tail
// ("October 12, 7 and 8 pm"), so the number before it is an hour too.
func (p *dateParser) clockAfterAnd(i int) bool {
	if i >= len(p.words) || p.words[i] != "and" {
		return false
	}
	_, k, ok := p.parseSingle(i+1, true)
	return ok && p.clockAhead(k)
}

// clockAhead reports whether word i reads as the continuation of a clock
// expression, which makes the number before it an hour and not a day. A
// comma in between keeps the day ("January 3 and 4, noon to 4 pm").
func (p *dateParser) clockAhead(i int) bool {
	if i >= len(p.words) || p.commaAfter(i-1) {
		return false
	}
	switch p.words[i] {
	case "am", "pm", "a.m", "p.m", "noon", "midnight", "to":
		return true
	}
	return false
}

var yearRe = regexp.MustCompile(`^20\d\d$`)

// dateHedges are the words the city puts before a range's end when the end
// is an estimate ("until approximately February 1").
var dateHedges = map[string]bool{"approximately": true, "approx": true, "about": true, "around": true}

func isDateJoiner(w string) bool {
	switch w {
	case "to", "-", "–", "—", "through", "until":
		return true
	}
	return false
}

// parseSingle parses one date mention at word i. If dayOnly, a bare day
// number is accepted (month inherited later).
func (p *dateParser) parseSingle(i int, dayOnly bool) (partialDate, int, bool) {
	var d partialDate
	j := i
	if j < len(p.words) {
		if wd, ok := weekdayNames[strings.TrimSuffix(p.words[j], "s")]; ok {
			d.wd = &wd
			j++
		}
	}
	if j < len(p.words) {
		if m, ok := monthNames[p.words[j]]; ok {
			d.month = m
			j++
		}
	}
	if j < len(p.words) {
		if n, err := strconv.Atoi(p.words[j]); err == nil && n >= 1 && n <= 31 {
			d.day = n
			j++
		}
	}
	if d.day == 0 || (d.month == 0 && !dayOnly) {
		return d, i, false
	}
	if j < len(p.words) {
		if n, err := strconv.Atoi(p.words[j]); err == nil && n >= 2000 && n <= 2100 {
			d.year = n
			j++
		}
	}
	return d, j, true
}

// parseWeekdaySet parses weekday-only patterns like "Monday to Friday",
// "Saturday and Sunday", "Fridays, Saturdays, and Sundays" at word i.
func (p *dateParser) parseWeekdaySet(i int) ([]time.Weekday, int, bool) {
	var wds []time.Weekday
	j := i
	rangeTo := false
	dash := false // the range token was a dash, which may instead separate what follows
	for j < len(p.words) {
		w := strings.TrimSuffix(p.words[j], "s")
		if wd, ok := weekdayNames[w]; ok {
			if rangeTo && len(wds) > 0 {
				for x := (wds[len(wds)-1] + 1) % 7; ; x = (x + 1) % 7 {
					wds = append(wds, x)
					if x == wd {
						break
					}
				}
				rangeTo = false
			} else {
				wds = append(wds, wd)
			}
			j++
			continue
		}
		if p.words[j] == "and" {
			j++
			continue
		}
		if (p.words[j] == "to" || p.words[j] == "-") && len(wds) > 0 && !rangeTo {
			rangeTo, dash = true, p.words[j] == "-"
			j++
			continue
		}
		break
	}
	if rangeTo && dash {
		// "Saturday and Sunday - 10 am to 5 pm": the dash was a separator
		rangeTo = false
		j--
	}
	if len(wds) == 0 || rangeTo {
		return nil, i, false
	}
	return wds, j, true
}

// parseLeadingDate parses a date expression at the start of s, resolving
// years against anchor (in ottrecidx.TZ). It returns the resolved spec, the
// unconsumed remainder of s, and whether a date was found at all.
func parseLeadingDate(s string, anchor time.Time) (dateSpec, string, bool) {
	// a leading holiday label ("Civic Holiday, Monday, August 3") precedes the
	// real date; strip it, but only trust the result when a single date
	// follows (holidays name a specific day, never a range or weekday set).
	if rest, ok := stripHolidayLabel(s); ok {
		if spec, rem, ok := parseLeadingDate(rest, anchor); ok && len(spec.Dates) == 1 && spec.wholeDays() {
			return spec, rem, true
		}
	}

	p := newDateParser(s)
	var spec dateSpec

	// "Until <date>": an end with no stated start
	if len(p.words) > 1 && (p.words[0] == "until" || p.words[0] == "through") {
		if d, j, ok := p.parseSingle(1, false); ok {
			t, amb := resolveDate(d, anchor)
			if !t.IsZero() {
				spec.To = t
				spec.Ambig = amb
				spec.Raw = strings.TrimRight(strings.TrimSpace(s[:p.starts[j-1]+len(p.words[j-1])]), ",.")
				return spec, p.rest(j), true
			}
		}
	}

	// weekday-only pattern (no month/day follows the weekday)
	if wds, j, ok := p.parseWeekdaySet(0); ok {
		if _, _, single := p.parseSingle(0, false); !single {
			spec.Weekdays = wds
			spec.Raw = strings.TrimSpace(s[:p.starts[j-1]+len(p.words[j-1])])
			return spec, p.rest(j), true
		}
	}

	first, j, ok := p.parseSingle(0, false)
	if !ok {
		return spec, s, false
	}
	parts := []partialDate{first}
	isRange := false
	for j < len(p.words) {
		w := p.words[j]
		if w == "until" && j+2 <= len(p.words) && strings.HasPrefix(p.rest(j), "until further notice") {
			spec.OpenEnded = true
			j += 3
			break
		}
		if isDateJoiner(w) && !isRange && len(parts) == 1 {
			// "December 14 until approximately February 1": the end is the
			// city's estimate, taken as written and marked
			at, hedged := j+1, false
			if at < len(p.words) && dateHedges[p.words[at]] {
				at, hedged = at+1, true
			}
			second, k, ok := p.parseSingle(at, !hedged)
			if !ok || (second.month == 0 && p.clockAhead(k)) {
				break // "July 3 - 10 am" is a date and a clock, not a range
			}
			if hedged {
				spec.Ambig = append(spec.Ambig, ambDateEndApprox)
			}
			parts = append(parts, second)
			isRange = true
			j = k
			continue
		}
		if w == "and" {
			if isRange {
				break // a range holds two dates; see the leftover check below
			}
			next, k, ok := p.parseSingle(j+1, true)
			if !ok || p.clockAhead(k) {
				break
			}
			parts = append(parts, next)
			j = k
			continue
		}
		// comma-enumerated days ("October 1, 2, 3, 4, 16, and 26",
		// "December 13, 14 and 21"): a bare day after a comma continues
		// the list unless it reads as a clock ("October 12, 7 am to 4 pm")
		if !isRange && p.commaAfter(j-1) {
			next, k, ok := p.parseSingle(j, true)
			if !ok || next.wd != nil || next.month != 0 || p.clockAhead(k) || p.clockAfterAnd(k) {
				break
			}
			parts = append(parts, next)
			j = k
			continue
		}
		break
	}

	// a trailing weekday restriction ("April 23 to June 15, Monday to
	// Friday, 8 am to 4 pm") is part of the date expression, unless a full
	// date follows the weekdays (then it's a garbled range instead)
	if j < len(p.words) {
		if _, isWd := weekdayNames[strings.TrimSuffix(p.words[j], "s")]; isWd {
			if wds, k, ok := p.parseWeekdaySet(j); ok {
				_, _, isDate := p.parseSingle(k, false)
				isMon := false
				if k < len(p.words) {
					_, isMon = monthNames[p.words[k]]
				}
				if !isDate && !isMon {
					spec.Weekdays = wds
					j = k
				}
			}
		}
	}

	end := min(p.starts[j-1]+len(p.words[j-1]), len(s))
	spec.Raw = strings.TrimRight(strings.TrimSpace(s[:end]), ",.")

	// inherit months for day-only mentions
	lastMonth := parts[0].month
	for i := range parts {
		if parts[i].month == 0 {
			parts[i].month = lastMonth
		} else {
			lastMonth = parts[i].month
		}
	}

	// resolve
	if isRange {
		from, to, amb := resolveRange(parts[0], parts[1], anchor)
		spec.Ambig = append(spec.Ambig, amb...)
		spec.From, spec.To = from, to
	} else {
		for _, pt := range parts {
			t, amb := resolveDate(pt, anchor)
			spec.Ambig = append(spec.Ambig, amb...)
			if !t.IsZero() {
				spec.Dates = append(spec.Dates, t)
			}
		}
		if spec.OpenEnded && len(spec.Dates) == 1 {
			spec.From = spec.Dates[0]
			spec.Dates = nil
		}
	}

	rest := p.rest(j)
	// a date-like leftover right after a parsed date means the text was
	// garbled ("Monday, July 6 to 10 Friday, July 10"); don't trust the parse
	// unless it can be repaired from the first and last mentions. So does one
	// after a joiner the range did not take ("Monday, December 21 to
	// Wednesday, December 23rd"): the date read so far is one end of a range
	// whose other end did not parse, not a day of its own. A month alone
	// after the joiner is a month-only end ("May 1 until September 2026"),
	// which findEmbeddedDate reads.
	if rest != "" {
		k, joined := j, false
		if !isRange && k+1 < len(p.words) && isDateJoiner(p.words[k]) {
			k, joined = k+1, true
		}
		if k < len(p.words) {
			w := p.words[k]
			_, isWd := weekdayNames[strings.TrimSuffix(w, "s")]
			_, isMon := monthNames[w]
			if joined && isMon {
				// only a month with a day after it that did not parse
				isMon = k+1 < len(p.words) && p.words[k+1][0] >= '0' && p.words[k+1][0] <= '9' && !yearRe.MatchString(p.words[k+1])
			}
			if isWd || isMon {
				if rep, ok := p.repairGarbledRange(first, anchor); ok {
					return rep, "", true
				}
				return dateSpec{Raw: spec.Raw, Ambig: []string{ambDateGarbled}}, s, false
			}
		}
		// a spec holds one form, dates or a range. A day after a range
		// ("October 6 to 8 and 10") and a range after days ("October 6 and
		// 8 to 10", which stops at the "and": "8 to" could be an hour) are
		// more of the date, and the spec read so far would leave them out.
		// The days end with no clock word, or they are hours ("October 6
		// and 8 to 10 pm").
		more := -1
		if isRange {
			if p.words[j] == "and" {
				more = j + 1
			}
		} else {
			// past the days of the list, to the joiner of a range
			t, sawAnd := j, false
			for t < len(p.words) {
				if p.words[t] == "and" {
					t, sawAnd = t+1, true
				} else if _, e, ok := p.parseSingle(t, true); ok {
					t = e
				} else {
					break
				}
			}
			if t < len(p.words) && isDateJoiner(p.words[t]) && (sawAnd || (t == j && len(parts) > 1)) {
				more = t + 1
			}
		}
		if more >= 0 {
			if _, e, ok := p.parseSingle(more, true); ok && !p.clockAhead(e) {
				return dateSpec{Raw: spec.Raw, Ambig: []string{ambDateGarbled}}, s, false
			}
		}
	}
	if spec.empty() {
		return spec, s, false
	}
	return spec, rest, true
}

// resolveDate resolves a partial date to a concrete date near anchor,
// validating against the written weekday when present.
func resolveDate(d partialDate, anchor time.Time) (time.Time, []string) {
	if d.month == 0 || d.day == 0 {
		return time.Time{}, []string{ambDateUnparsed}
	}
	if d.year != 0 {
		t := time.Date(d.year, d.month, d.day, 0, 0, 0, 0, ottrecidx.TZ)
		if t.Day() != d.day {
			return time.Time{}, []string{ambDateUnparsed}
		}
		if d.wd != nil && t.Weekday() != *d.wd {
			return t, []string{ambWeekdayMismatch}
		}
		return t, nil
	}
	if anchor.IsZero() {
		return time.Time{}, []string{ambYearUnconfirmed}
	}
	var cands []time.Time
	for _, y := range []int{anchor.Year() - 1, anchor.Year(), anchor.Year() + 1} {
		t := time.Date(y, d.month, d.day, 0, 0, 0, 0, ottrecidx.TZ)
		if t.Day() == d.day { // reject e.g. Feb 30 rollover
			cands = append(cands, t)
		}
	}
	if len(cands) == 0 {
		return time.Time{}, []string{ambDateUnparsed}
	}
	if d.wd != nil {
		var match []time.Time
		for _, t := range cands {
			if t.Weekday() == *d.wd {
				match = append(match, t)
			}
		}
		switch len(match) {
		case 1:
			// a schedule notice a year out is far less likely than a typo'd
			// weekday on a near date
			if near := nearest(cands, anchor); match[0].Sub(anchor).Abs() > 300*24*time.Hour &&
				near.Sub(anchor).Abs() < 90*24*time.Hour {
				return near, []string{ambWeekdayMismatch}
			}
			// the weekday agrees, but half a year or more from the anchor
			// is as likely a typo'd weekday or a stale notice ("Saturday,
			// May 8" read in August lands in the next year)
			if match[0].Sub(anchor).Abs() > unconfirmedDays*24*time.Hour {
				return match[0], []string{ambYearUnconfirmed}
			}
			return match[0], nil
		case 0:
			return nearest(cands, anchor), []string{ambWeekdayMismatch}
		default:
			return nearest(match, anchor), []string{ambYearAmbiguous}
		}
	}
	t := nearest(cands, anchor)
	if t.Sub(anchor).Abs() > unconfirmedDaysNoWeekday*24*time.Hour {
		return t, []string{ambYearUnconfirmed}
	}
	return t, nil
}

// repairGarbledRange salvages a garbled range ("Monday, July 6 to 10
// Friday, July 10") from its first and last date mentions, but only when
// both carry weekdays that agree with the resolved dates in the same year:
// that double validation is what makes the repair trustworthy. The
// date-garbled marker stays on the result.
func (p *dateParser) repairGarbledRange(first partialDate, anchor time.Time) (dateSpec, bool) {
	if first.wd == nil || first.month == 0 || first.day == 0 {
		return dateSpec{}, false
	}
	// find the last full single mention that consumes the rest of the text
	for k := len(p.words) - 1; k > 0; k-- {
		last, end, ok := p.parseSingle(k, false)
		if !ok || end != len(p.words) || last.wd == nil {
			continue // keep scanning for a mention that includes the weekday
		}
		from, to, amb := resolveRange(first, last, anchor)
		if from.IsZero() || to.IsZero() || len(amb) > 0 {
			return dateSpec{}, false
		}
		return dateSpec{
			From: from, To: to,
			Raw:   strings.TrimRight(strings.TrimSpace(p.src), ",."),
			Ambig: []string{ambDateGarbled},
		}, true
	}
	return dateSpec{}, false
}

// resolveRange resolves a from/to date range jointly: each candidate year
// places both endpoints (the "to" rolling into the next year for ranges like
// December 20 to January 2), scored by how many written weekdays agree, with
// ties broken by anchor proximity. A typo in one endpoint's weekday then
// can't drag the whole range a year away (it just gets marked).
func resolveRange(from, to partialDate, anchor time.Time) (time.Time, time.Time, []string) {
	if from.month == 0 || from.day == 0 || to.month == 0 || to.day == 0 {
		return time.Time{}, time.Time{}, []string{ambDateUnparsed}
	}
	if from.year != 0 || to.year != 0 {
		// explicit years: resolve directly
		f, ambF := resolveDate(from, anchor)
		t, ambT := resolveDate(to, anchor)
		if to.year == 0 && !f.IsZero() {
			t = time.Date(f.Year(), to.month, to.day, 0, 0, 0, 0, ottrecidx.TZ)
			if t.Before(f) {
				t = t.AddDate(1, 0, 0)
			}
			ambT = nil
			if to.wd != nil && t.Weekday() != *to.wd {
				ambT = []string{ambWeekdayMismatch}
			}
		}
		amb := append(ambF, ambT...)
		if f.IsZero() || t.IsZero() || t.Before(f) {
			return time.Time{}, time.Time{}, append(amb, ambDateRangeInvalid)
		}
		return f, t, amb
	}
	type cand struct {
		f, t     time.Time
		score    int
		mismatch bool
	}
	var cands []cand
	for _, y := range []int{anchor.Year() - 1, anchor.Year(), anchor.Year() + 1} {
		f := time.Date(y, from.month, from.day, 0, 0, 0, 0, ottrecidx.TZ)
		if f.Day() != from.day {
			continue
		}
		ty := y
		if to.month < from.month || (to.month == from.month && to.day < from.day) {
			ty = y + 1
		}
		t := time.Date(ty, to.month, to.day, 0, 0, 0, 0, ottrecidx.TZ)
		if t.Day() != to.day {
			continue
		}
		c := cand{f: f, t: t}
		if from.wd != nil {
			if f.Weekday() == *from.wd {
				c.score++
			} else {
				c.mismatch = true
			}
		}
		if to.wd != nil {
			if t.Weekday() == *to.wd {
				c.score++
			} else {
				c.mismatch = true
			}
		}
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		return time.Time{}, time.Time{}, []string{ambDateUnparsed}
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if c.score > best.score ||
			(c.score == best.score && rangeDist(c.f, c.t, anchor) < rangeDist(best.f, best.t, anchor)) {
			best = c
		}
	}
	var amb []string
	if best.mismatch {
		amb = append(amb, ambWeekdayMismatch)
	}
	switch d := rangeDist(best.f, best.t, anchor); {
	case from.wd == nil && to.wd == nil && d > unconfirmedDaysNoWeekday*24*time.Hour:
		amb = append(amb, ambYearUnconfirmed)
	case (from.wd != nil || to.wd != nil) && d > unconfirmedDays*24*time.Hour:
		amb = append(amb, ambYearUnconfirmed)
	}
	return best.f, best.t, amb
}

// unconfirmedDays is how far from the anchor a weekday-agreed resolution may
// land before it is marked date-year-unconfirmed: half a year, past which
// the agreement is as likely a typo'd weekday or a stale notice.
const unconfirmedDays = 183

// unconfirmedDaysNoWeekday is the same limit for a date written with no
// weekday, where the nearest candidate year is all there is to go on.
const unconfirmedDaysNoWeekday = 210

// rangeDist is the distance from the anchor to the range [f, t]: zero when
// the anchor falls inside it, as ottrecidx's effective ranges prefer the
// year that covers the anchor ("June 2 to December 31" read on December 10
// is this year's, not next year's), else the distance to its start.
func rangeDist(f, t, anchor time.Time) time.Duration {
	if !anchor.Before(f) && anchor.Before(t.AddDate(0, 0, 1)) {
		return 0
	}
	return f.Sub(anchor).Abs()
}

// restIsTrivial reports whether the remainder after a date parse is empty or
// a pure parenthetical ("Monday, February 16 (Family Day)"), i.e. the text
// was only a date.
func restIsTrivial(rest string) bool {
	rest = strings.Trim(rest, " .,")
	return rest == "" || (strings.HasPrefix(rest, "(") && strings.HasSuffix(rest, ")"))
}

func nearest(cands []time.Time, anchor time.Time) time.Time {
	best := cands[0]
	for _, t := range cands[1:] {
		if t.Sub(anchor).Abs() < best.Sub(anchor).Abs() {
			best = t
		}
	}
	return best
}

// Words that introduce a prose-embedded date and say which side of a span
// it is ("closed from March 23 to April 12", "closed until November 30",
// "closed between November 3 and February 1", "closed starting May 1").
var (
	embeddedFromWords    = map[string]bool{"from": true, "starting": true, "beginning": true, "effective": true, "starts": true}
	embeddedToWords      = map[string]bool{"until": true, "till": true, "through": true, "ends": true, "ending": true}
	embeddedBetweenWords = map[string]bool{"between": true}
	// prepositions dropped from the remainder along with the date; verbs
	// ("ends", "starts") stay so the sentence still reads
	embeddedDropWords = map[string]bool{"from": true, "starting": true, "beginning": true, "effective": true, "until": true, "till": true, "through": true, "between": true, "on": true}
)

// embeddedJoinRe matches the joiner to the second date of a two-sided span.
var embeddedJoinRe = regexp.MustCompile(`^[ ,]*(?:and|to|until|through)\s+`)

// edgeClockRe matches a clock written on the end of a date ("May 21 at 5
// pm"); edgeClockRangeRe is what makes it the start of a range instead
// ("at 5 pm to 7 pm").
var (
	edgeClockRe      = regexp.MustCompile(`(?i)^[ ,]*at\s+(` + clockTokenPat + `)\b`)
	edgeClockRangeRe = regexp.MustCompile(`(?i)^\s*(?:to|until|through|-|–|—)\s*` + clockTokenPat + `\b`)
)

// edgeClock reads a clock written on the end of a date at the start of s,
// as the single-ended mention it makes for that day (open-end for a start,
// open-start for an end), and the length of text it takes: nil and 0 when
// there is none or it starts a clock range, nil and the length when it has
// no plausible reading (the date's text still holds it, and the caller
// marks the spec time-unparsed: the day the clock is on is not whole). The
// mention has no span of its own: the date span holds it.
func edgeClock(s string, openStart bool) (*clockMention, int) {
	m := edgeClockRe.FindStringSubmatchIndex(s)
	if m == nil || edgeClockRangeRe.MatchString(s[m[1]:]) {
		return nil, 0
	}
	cm, ok := singleEndedMention(strings.Join(strings.Fields(s[:m[1]]), " "), s[m[2]:m[3]], openStart, false)
	if !ok {
		return nil, m[1]
	}
	return &cm, m[1]
}

// embeddedMonthYearRe matches a month-only end ("until September 2026").
var embeddedMonthYearRe = regexp.MustCompile(`(?i)^([a-z]+)\s+(20\d\d)\b`)

// embeddedMonthRe matches a bare month-only end ("until October."): a word
// followed by punctuation, the end, or another word, never a day or a year.
var embeddedMonthRe = regexp.MustCompile(`(?i)^([a-z]+)(?:\s*$|\s*[.,;:!)]|\s+[a-z])`)

const (
	ambDateMonthOnly   = "date-month-only"      // an end given as a month, taken as its last day
	ambDateEndUnstated = "date-end-unstated"    // a start with no end found ("from August 22 to spring 2028")
	ambDateEndApprox   = "date-end-approximate" // an end the city gave as an estimate ("until approximately February 1")
)

// findEmbeddedDate finds a date expression inside a sentence, as opposed to
// leading it, and returns the resolved spec, the span of the expression
// together with its introducing preposition, and whether one was found.
// Only expressions led by a weekday or month name (optionally introduced by
// a from/until/between word) are considered, so "may be cancelled" and clock
// ranges are not dates. A garbled expression is found too: a spec with no
// dates and the date-garbled marker, and no span.
func findEmbeddedDate(s string, anchor time.Time) (dateSpec, span, bool) {
	locs := wordRe.FindAllStringIndex(s, -1)
	word := func(i int) string {
		return strings.Trim(strings.ToLower(s[locs[i][0]:locs[i][1]]), ",.;:!()")
	}
	dateish := func(i int) bool {
		if i >= len(locs) {
			return false
		}
		w := word(i)
		_, isWd := weekdayNames[strings.TrimSuffix(w, "s")]
		_, isMon := monthNames[w]
		return isWd || isMon
	}
	reopening := func(i int) bool {
		// "return to regular hours Friday, June 12", "will reopen beginning
		// Sunday, May 10": the date is when the notice stops applying
		for k := max(0, i-4); k < i; k++ {
			switch word(k) {
			case "reopen", "reopens", "reopening", "return", "returns", "returning", "resume", "resumes", "resuming":
				return true
			}
		}
		return false
	}
	skipTo := 0 // byte offset; words inside a skipped reopening date
	for i := range locs {
		if locs[i][0] < skipTo {
			continue
		}
		w := word(i)
		intro, dateAt := "", -1
		switch {
		case (embeddedFromWords[w] || embeddedToWords[w] || embeddedBetweenWords[w] || w == "on") && dateish(i+1):
			intro, dateAt = w, i+1
		case dateish(i):
			dateAt = i
		default:
			continue
		}
		if reopening(i) {
			if r, _, ok := parseLeadingDate(s[locs[dateAt][0]:], anchor); ok {
				skipTo = locs[dateAt][0] + len(r.Raw)
			}
			continue
		}
		cut := locs[i][0]
		if !embeddedDropWords[intro] {
			cut = locs[dateAt][0]
		}
		sub := s[locs[dateAt][0]:]

		var spec dateSpec
		end := 0
		if embeddedToWords[intro] {
			// "until September 2026": a month-only end is its last day
			if m := embeddedMonthYearRe.FindStringSubmatch(sub); m != nil {
				if mon, ok := monthNames[strings.ToLower(m[1])]; ok {
					y, _ := strconv.Atoi(m[2])
					spec.To = time.Date(y, mon+1, 0, 0, 0, 0, 0, ottrecidx.TZ)
					spec.Raw = m[0]
					spec.Ambig = []string{ambDateMonthOnly}
					end = locs[dateAt][0] + len(m[0])
				}
			} else if m := embeddedMonthRe.FindStringSubmatch(sub); m != nil {
				// "closed until October": the first such month ending on
				// or after the anchor, since "until" looks ahead
				if mon, ok := monthNames[strings.ToLower(m[1])]; ok {
					y := anchor.Year()
					if mon < anchor.Month() {
						y++
					}
					spec.To = time.Date(y, mon+1, 0, 0, 0, 0, 0, ottrecidx.TZ)
					spec.Raw = m[1]
					spec.Ambig = []string{ambDateMonthOnly}
					if spec.To.Sub(anchor).Abs() > unconfirmedDaysNoWeekday*24*time.Hour {
						// far off, the year is a guess like any undated one:
						// "until October" read in November is next October,
						// or a notice left up
						spec.Ambig = append(spec.Ambig, ambYearUnconfirmed)
					}
					end = locs[dateAt][0] + len(m[1])
				}
			}
		}
		if end == 0 {
			var ok bool
			spec, _, ok = parseLeadingDate(sub, anchor)
			if !ok && len(spec.Ambig) > 0 {
				// a garbled date ("from Tuesday, October 5 to 9 Thursday,
				// October 8"): the sentence has a date and it did not
				// parse. Looking further would find its last words, a date
				// by themselves. No span: where it ends is not known.
				return spec, span{}, true
			}
			if !ok {
				continue
			}
			end = locs[dateAt][0] + len(spec.Raw)
		}

		// the second side of a two-sided span, possibly a month-only end
		// ("starting May 1 until September 2026"); a clock on the first
		// date is the start clock of the range ("between Thursday, May 21
		// at 5 pm and Friday, May 22 ...") and is taken only when a second
		// date follows
		if (embeddedBetweenWords[intro] || embeddedFromWords[intro]) && len(spec.Dates) == 1 && spec.From.IsZero() {
			startClock, clockLen := edgeClock(s[end:], false)
			if m := embeddedJoinRe.FindString(s[end+clockLen:]); m != "" {
				tail := s[end+clockLen+len(m):]
				if second, _, ok := parseLeadingDate(tail, anchor); ok && len(second.Dates) == 1 {
					spec.From, spec.To = spec.Dates[0], second.Dates[0]
					spec.Dates = nil
					spec.Ambig = append(spec.Ambig, second.Ambig...)
					spec.StartClock = startClock
					if startClock == nil && clockLen > 0 {
						spec.Ambig = append(spec.Ambig, ambTimeUnparsed)
					}
					end += clockLen + len(m) + len(second.Raw)
				} else if my := embeddedMonthYearRe.FindStringSubmatch(tail); my != nil {
					if mon, ok := monthNames[strings.ToLower(my[1])]; ok {
						y, _ := strconv.Atoi(my[2])
						spec.From, spec.To = spec.Dates[0], time.Date(y, mon+1, 0, 0, 0, 0, 0, ottrecidx.TZ)
						spec.Dates = nil
						spec.Ambig = append(spec.Ambig, ambDateMonthOnly)
						spec.StartClock = startClock
						if startClock == nil && clockLen > 0 {
							spec.Ambig = append(spec.Ambig, ambTimeUnparsed)
						}
						end += clockLen + len(m) + len(my[0])
					}
				}
			}
		}
		switch {
		case embeddedBetweenWords[intro] && len(spec.Dates) == 2:
			spec.From, spec.To = spec.Dates[0], spec.Dates[1]
			spec.Dates = nil
		case embeddedToWords[intro] && len(spec.Dates) == 1:
			spec.To = spec.Dates[0]
			spec.Dates = nil
		case embeddedFromWords[intro] && len(spec.Dates) == 1:
			// a start with no end found: open, and marked unless the
			// sentence says until further notice
			spec.From = spec.Dates[0]
			spec.Dates = nil
			spec.OpenEnded = true
			if !untilNoticeRe.MatchString(s) {
				spec.Ambig = append(spec.Ambig, ambDateEndUnstated)
			}
		}
		if !spec.From.IsZero() && !spec.To.IsZero() && spec.To.Before(spec.From) {
			// the two ends were resolved one by one, each to the year nearest
			// the anchor, and came out the wrong way round ("between November
			// 3 and February 1" read in June): no range, and a notice dated by
			// it would apply on no day at all
			return dateSpec{
				Raw:   strings.TrimSpace(s[cut:end]),
				Ambig: append(spec.Ambig, ambDateRangeInvalid),
			}, span{start: cut, end: end, kind: spanDate}, true
		}
		if spec.empty() {
			continue
		}
		// a clock on the end date is the end clock of the range ("until
		// Monday, September 21 at 4 pm"); a month has no clock
		if !spec.To.IsZero() && !slices.Contains(spec.Ambig, ambDateMonthOnly) {
			var n int
			spec.EndClock, n = edgeClock(s[end:], true)
			if spec.EndClock == nil && n > 0 {
				spec.Ambig = append(spec.Ambig, ambTimeUnparsed)
			}
			end += n
		}
		spec.Raw = strings.TrimSpace(s[cut:end])
		return spec, span{start: cut, end: end, kind: spanDate}, true
	}
	return dateSpec{}, span{}, false
}
