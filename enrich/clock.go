package enrich

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ottrec/scraper/schema"
)

const (
	ambMeridiemInferred  = "meridiem-inferred"  // missing am/pm resolved by context
	ambMeridiemAmbiguous = "meridiem-ambiguous" // missing am/pm, several readings fit, or the slots fit two equally
	ambTimeUnparsed      = "time-unparsed"      // a clock time no finder read
	// the notice names a session by its start time alone ("Lane swim, 3:30
	// pm, cancelled"): the one slot of the activity starting then on the
	// notice's dates, whose end is the schedule's
	ambTimeStartOnly = "time-start-only"
)

const clockTokenPat = `(?:\d{1,2}(?::\d{2})?(?:\s*(?:a\.?m\.?|p\.?m\.?))?|noon|midnight)`

// clockRangeRe matches a clock range together with the preposition that
// introduces it, when one does ("from 11 am to 2 pm", "between 7:30 and
// 10:30 am"). "and" joins a range only after "between" (findClockRanges
// checks): "7 and 8 pm" is two times.
var clockRangeRe = regexp.MustCompile(`(?i)(?:\b(from|between)\s+)?\b(` + clockTokenPat + `)\s*(to|until|through|and|-|–|—)\s*(` + clockTokenPat + `)\b`)

var clockSideRe = regexp.MustCompile(`(?i)^(?:(\d{1,2})(?::(\d{2}))?\s*(a\.?m\.?|p\.?m\.?)?|(noon)|(midnight))$`)

// clockMention is one clock range found in text, with all candidate
// interpretations when meridiems are missing. Single-ended mentions
// ("closed until noon") synthesize the affected portion of the day and set
// OpenStart/OpenEnd.
type clockMention struct {
	Text      string
	Span      span // where in the text it was found
	Cands     []schema.ClockRange
	Inferred  bool // a meridiem was missing and had to be inferred
	OpenStart bool // "until X": affected from start of day to X
	OpenEnd   bool // "at/from X on": affected from X to end of day
	EndEarly  bool // "will end at X": a time change, not a closure
	// StartOnly marks a session named by its start time: Cands is the one
	// slot's range and Text the time as written (sessionsByStart)
	StartOnly bool
}

// parseClockSide parses one side of a clock range into minutes from midnight
// and whether the meridiem was explicit.
func parseClockSide(s string) (minutes int, explicit bool, ok bool) {
	m := clockSideRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false, false
	}
	switch {
	case m[4] != "":
		return 12 * 60, true, true
	case m[5] != "":
		return 0, true, true
	}
	h, _ := strconv.Atoi(m[1])
	var mm int
	if m[2] != "" {
		mm, _ = strconv.Atoi(m[2])
	}
	if h < 1 || h > 12 || mm > 59 {
		return 0, false, false
	}
	switch strings.ToLower(strings.ReplaceAll(m[3], ".", "")) {
	case "am":
		if h == 12 {
			h = 0
		}
		return h*60 + mm, true, true
	case "pm":
		if h != 12 {
			h += 12
		}
		return h*60 + mm, true, true
	}
	return h%12*60 + mm, false, true
}

// findClockRanges finds the clock ranges in s and returns them with their
// spans; s is left alone. A match must have an explicit meridiem,
// noon/midnight, or minutes on at least one side (so "December 13 and 14"
// is not a clock range), and "and" joins the two sides only after
// "between" ("between 7:30 and 10:30 am"; "Lane swim at 7 and 8 pm" has no
// range). The span takes the "from" or "between" that introduced the range
// with it, so the preposition goes with its object; the mention's text is
// the range's words. s is one unclaimed segment of a sentence
// (claimClockRanges), so a span is an offset into that segment.
func findClockRanges(s string) []clockMention {
	var out []clockMention
	pos := 0
	for pos < len(s) {
		loc := clockRangeRe.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			break
		}
		prep, a, joiner, b := "", s[pos+loc[4]:pos+loc[5]], s[pos+loc[6]:pos+loc[7]], s[pos+loc[8]:pos+loc[9]]
		if loc[2] >= 0 {
			prep = strings.ToLower(s[pos+loc[2] : pos+loc[3]])
		}
		var cands []schema.ClockRange
		var inferred bool
		if (clockish(a) || clockish(b)) && (strings.ToLower(joiner) != "and" || prep == "between") {
			cands, inferred = clockCandidates(a, b)
		}
		start, clockStart, end := pos+loc[0], pos+loc[4], pos+loc[1]
		pos = end
		if len(cands) == 0 {
			continue // not a clock range
		}
		out = append(out, clockMention{
			Text:     strings.Join(strings.Fields(s[clockStart:end]), " "),
			Span:     span{start: start, end: end, kind: spanClock},
			Cands:    cands,
			Inferred: inferred,
		})
	}
	return out
}

// clocksAndKeywords reports whether s is clock ranges, with or without
// effect keywords, and nothing else ("11:45 am to 12:45 pm", "8:30 to 10
// am, added"): a line with no subject of its own, which completes the
// statement above it in a list.
func clocksAndKeywords(s string) bool {
	sent := &sentence{src: s}
	if len(sent.claimClockRanges()) == 0 {
		return false
	}
	for _, c := range sent.clauses() {
		if c.kind != clauseKeyword && c.kind != clauseConjunction {
			return false
		}
	}
	return true
}

// clockish reports whether one side of a range looks unambiguously like a
// clock time on its own.
func clockish(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.Contains(s, ":") || strings.Contains(s, "am") || strings.Contains(s, "pm") ||
		strings.Contains(s, "a.m") || strings.Contains(s, "p.m") || s == "noon" || s == "midnight"
}

// clockCandidates enumerates the plausible readings of a clock range,
// resolving missing meridiems. Explicit both sides yields one candidate
// (overnight allowed); otherwise start<end readings, preferring spans of at
// most 12h (the conventional reading of "4:15 to 5:15 pm") ordered shortest
// first.
func clockCandidates(a, b string) ([]schema.ClockRange, bool) {
	av, aok, ok1 := parseClockSide(a)
	bv, bok, ok2 := parseClockSide(b)
	if !ok1 || !ok2 {
		return nil, false
	}
	if aok && bok {
		e := bv
		if e <= av {
			e += 24 * 60 // overnight
		}
		return []schema.ClockRange{{Start: schema.ClockTime(av), End: schema.ClockTime(e)}}, false
	}
	avs := []int{av}
	if !aok && av+12*60 < 24*60 {
		avs = append(avs, av+12*60)
	}
	bvs := []int{bv}
	if !bok && bv+12*60 < 24*60 {
		bvs = append(bvs, bv+12*60)
	}
	var cands []schema.ClockRange
	for _, s := range avs {
		for _, e := range bvs {
			if e > s && e-s <= 18*60 {
				cands = append(cands, schema.ClockRange{Start: schema.ClockTime(s), End: schema.ClockTime(e)})
			}
		}
	}
	// when any reading fits in 12h, drop the implausible longer ones
	short := slices.DeleteFunc(slices.Clone(cands), func(r schema.ClockRange) bool {
		return r.End-r.Start > 12*60
	})
	if len(short) > 0 {
		cands = short
	}
	// stable: readings of equal length stay in am-before-pm order
	slices.SortStableFunc(cands, func(a, b schema.ClockRange) int {
		return int((a.End - a.Start) - (b.End - b.Start))
	})
	return cands, true
}

// claimClockRanges finds the clock ranges in each unclaimed segment of the
// sentence and claims them.
func (s *sentence) claimClockRanges() []clockMention {
	var out []clockMention
	for _, seg := range s.segments() {
		for _, cm := range findClockRanges(s.src[seg.start:seg.end]) {
			cm.Span.start += seg.start
			cm.Span.end += seg.start
			s.claim(cm.Span)
			out = append(out, cm)
		}
	}
	return out
}

var (
	endAtRe       = regexp.MustCompile(`(?i)\b(?:will end|ends|ending)\s+(?:at|by)\s+(` + clockTokenPat + `)`)
	closedUntilRe = regexp.MustCompile(`(?i)\b(closed|will be closed)\s+until\s+(` + clockTokenPat + `)`)
	closedAtRe    = regexp.MustCompile(`(?i)\b(closed|closes|closing|will close)\s+at\s+(` + clockTokenPat + `)`)
	// a late opening is a closure until then
	openAtRe = regexp.MustCompile(`(?i)\b(will open|opens|opening)\s+at\s+(` + clockTokenPat + `)`)
)

// singleEndedPats are the single-ended mention patterns in the order they
// are tried. keepKeyword leaves the keyword out of the span (it drives the
// effect); "will end at X" is spanned wholesale and flagged EndEarly.
var singleEndedPats = []struct {
	re                               *regexp.Regexp
	openStart, endEarly, keepKeyword bool
}{
	{closedUntilRe, true, false, true},
	{closedAtRe, false, false, true},
	{openAtRe, true, false, true},
	{endAtRe, false, true, false},
}

// claimSingleEnded finds the single-ended time mentions in the unclaimed
// segments of the sentence ("The pool is closed until noon", "closed at
// 7:30 pm", "Public swim will end at 6 pm") and claims them. Each pattern
// is tried in every segment, then around each span of whole days, before
// the next pattern; the first match is claimed, and the search starts over
// on what is left, so a mention is found once and no pattern reads across
// any other span. A mention whose time has no plausible reading ("closes at
// 12", "closed until midnight") is claimed and yields nothing, and unread
// reports it: the pattern says a time bounds the notice, so the notice is
// not the whole day's (processSentence marks it time-unparsed).
func (s *sentence) claimSingleEnded() (out []clockMention, unread bool) {
	for {
		cm, sps, ok := s.firstSingleEnded()
		if !ok {
			break
		}
		claimed := len(s.spans)
		for _, sp := range sps {
			s.claim(sp)
		}
		if len(s.spans) == claimed {
			break
		}
		if len(cm.Cands) > 0 {
			out = append(out, cm)
		} else {
			unread = true
		}
	}
	return out, unread
}

// firstSingleEnded returns the first single-ended mention in the unclaimed
// segments, pattern by pattern, with the spans to claim for it.
func (s *sentence) firstSingleEnded() (clockMention, []span, bool) {
	for _, p := range singleEndedPats {
		for _, seg := range s.segments() {
			m := p.re.FindStringSubmatchIndex(s.src[seg.start:seg.end])
			if m == nil {
				continue
			}
			for i := range m {
				if m[i] >= 0 {
					m[i] += seg.start
				}
			}
			sp := span{start: m[0], end: m[1], kind: spanSingle}
			if p.keepKeyword {
				sp.start = m[3]
			}
			text := strings.Join(strings.Fields(s.src[m[0]:m[1]]), " ")
			cm, _ := singleEndedMention(text, s.src[m[len(m)-2]:m[len(m)-1]], p.openStart, p.endEarly)
			cm.Span = sp
			return cm, []span{sp}, true
		}
		if cm, sps, ok := s.bridgedSingleEnded(p.re, p.openStart, p.endEarly, p.keepKeyword); ok {
			return cm, sps, true
		}
	}
	return clockMention{}, nil, false
}

// bridgedSingleEnded finds a single-ended mention written around a span of
// whole days: "The pool will be closed on Thursday, October 15 until 3 pm"
// is closed until 3 pm on the 15th, and "will close on Friday, June 12 at 4
// pm" closes at 4 pm that day. The pattern reads the segment before the span
// and the segment after it as one text and must start in the first and take
// its clock from the second. A range, an open end and a date with a clock
// of its own are not whole days (dateSpec.wholeDays): a clock after one of
// those is the date grammar's, or stays unread.
func (s *sentence) bridgedSingleEnded(re *regexp.Regexp, openStart, endEarly, keepKeyword bool) (clockMention, []span, bool) {
	segs := s.segments()
	for _, d := range s.spans {
		if !d.days {
			continue
		}
		li := slices.IndexFunc(segs, func(g span) bool { return g.end == d.start })
		ri := slices.IndexFunc(segs, func(g span) bool { return g.start == d.end })
		if li < 0 || ri < 0 {
			continue
		}
		left, right := segs[li], segs[ri]
		joined := s.src[left.start:left.end] + " " + s.src[right.start:right.end]
		cut := left.end - left.start // the joining space, in joined
		m := re.FindStringSubmatchIndex(joined)
		if m == nil || m[0] >= cut || m[len(m)-2] <= cut {
			continue
		}
		var sps []span
		if !keepKeyword {
			sps = append(sps, span{start: left.start + m[0], end: left.end, kind: spanSingle})
		}
		after := span{start: right.start, end: right.start + m[1] - cut - 1, kind: spanSingle}
		sps = append(sps, after)
		text := strings.Join(strings.Fields(joined[m[0]:m[1]]), " ")
		cm, _ := singleEndedMention(text, joined[m[len(m)-2]:m[len(m)-1]], openStart, endEarly)
		cm.Span = after
		return cm, sps, true
	}
	return clockMention{}, nil, false
}

// startMention is a session named by its start time alone: the time as
// written and its readings in minutes, both meridiems when it has none.
type startMention struct {
	Text     string
	Cands    []int
	Inferred bool // no meridiem of its own
}

var (
	// startListRe matches a comma clause that is nothing but clock times
	// ("3:30 pm", "6:15 and 7:20 pm")
	startListRe  = regexp.MustCompile(`(?i)^\s*` + clockTokenPat + `(?:\s*(?:and|&)\s*` + clockTokenPat + `)*[. ]*$`)
	clockTokenRe = regexp.MustCompile(`(?i)` + clockTokenPat)
)

// claimStartTimes finds the comma clauses that are nothing but clock times
// and claims them: "Lane swim, 3:30 pm, cancelled", "Roller skating, 6:15
// and 7:20 pm, cancelled". Each time is the start of a session, which the
// subject's slots resolve (sessionsByStart); "8:30 and 9:30 am" is two
// starts, not a range. The clause comes after another (the subject), lies
// in one unclaimed segment, and holds at least one time that is a clock by
// itself (minutes, a meridiem, noon); a time with no meridiem has both
// readings. A clause with a time that has no reading is left unclaimed.
func (s *sentence) claimStartTimes() []startMention {
	var out []startMention
	segs := s.segments()
	for start, first := 0, true; start <= len(s.src); first = false {
		end := len(s.src)
		if i := strings.IndexByte(s.src[start:], ','); i >= 0 {
			end = start + i
		}
		a, b := start, end
		start = end + 1
		text := s.src[a:b]
		if first || !startListRe.MatchString(text) || !unreadClockRe.MatchString(text) ||
			!slices.ContainsFunc(segs, func(g span) bool { return g.start <= a && b <= g.end }) {
			continue
		}
		var ms []startMention
		for _, loc := range clockTokenRe.FindAllStringIndex(text, -1) {
			tok := text[loc[0]:loc[1]]
			v, explicit, ok := parseClockSide(tok)
			if !ok {
				ms = nil
				break
			}
			if strings.Count(tok, ".") == 1 {
				tok = strings.TrimSuffix(tok, ".") // the sentence's period, not "p.m."
			}
			m := startMention{Text: strings.Join(strings.Fields(tok), " "), Cands: []int{v}, Inferred: !explicit}
			if !explicit && v+12*60 < 24*60 {
				m.Cands = append(m.Cands, v+12*60)
			}
			ms = append(ms, m)
		}
		if len(ms) == 0 {
			continue
		}
		lead := len(text) - len(strings.TrimLeft(text, " "))
		trail := len(text) - len(strings.TrimRight(text, " "))
		s.claim(span{start: a + lead, end: b - trail, kind: spanStart})
		out = append(out, ms...)
	}
	return out
}

// unreadClockRe matches a clock time by what makes it one: minutes, a
// meridiem, noon or midnight.
var unreadClockRe = regexp.MustCompile(`(?i)\b(?:\d{1,2}:\d{2}(?:\s*[ap]\.?m\b)?|\d{1,2}\s*[ap]\.?m\b|noon\b|midnight\b)`)

// unreadClock reports whether a clock time is left in an unclaimed segment
// of the sentence, after the finders: a time written in a form none of them
// reads ("Lane swim, 3:30 pm, cancelled", "Roller skating, 6:15 and 7:20
// pm, cancelled", "closed from Monday to Friday until 3 pm").
func (s *sentence) unreadClock() bool {
	for _, seg := range s.segments() {
		if unreadClockRe.MatchString(s.src[seg.start:seg.end]) {
			return true
		}
	}
	return false
}

// singleEndedMention builds the mention for a single-ended time: the part
// of the day from clockStr to its end (open-end) or from the start of the
// day to it (open-start), with both meridiems as candidates when it has
// none. ok is false when the clock has no plausible reading (midnight, an
// hour past 12), and the mention then has no candidates.
func singleEndedMention(text, clockStr string, openStart, endEarly bool) (clockMention, bool) {
	cm := clockMention{Text: text, OpenStart: openStart, OpenEnd: !openStart, EndEarly: endEarly}
	v, explicit, ok := parseClockSide(clockStr)
	if !ok || v <= 0 || v >= 24*60 {
		return cm, false
	}
	vs := []int{v}
	if !explicit && v+12*60 < 24*60 {
		vs = append(vs, v+12*60)
	}
	for _, x := range vs {
		if openStart {
			cm.Cands = append(cm.Cands, schema.ClockRange{Start: 0, End: schema.ClockTime(x)})
		} else {
			cm.Cands = append(cm.Cands, schema.ClockRange{Start: schema.ClockTime(x), End: 24 * 60})
		}
	}
	cm.Inferred = !explicit
	return cm, true
}
