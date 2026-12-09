package enrich

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ottrec/scraper/schema"
)

func TestFindClockRanges(t *testing.T) {
	for _, tc := range []struct {
		in       string
		first    schema.ClockRange // best (first) candidate of the first mention
		spans    []string          // the text of each mention's span
		text     string            // the first mention's text, when not its span's words
		cands    int               // candidates of the first mention
		inferred bool
	}{
		{in: "Aquafit, 8:05 to 9 am, cancelled", first: schema.ClockRange{Start: 8*60 + 5, End: 9 * 60}, spans: []string{"8:05 to 9 am"}, cands: 1, inferred: true},
		{in: "Noon to 5 pm", first: schema.ClockRange{Start: 12 * 60, End: 17 * 60}, spans: []string{"Noon to 5 pm"}, cands: 1},
		{in: "4:15 to 5:15 pm", first: schema.ClockRange{Start: 16*60 + 15, End: 17*60 + 15}, spans: []string{"4:15 to 5:15 pm"}, cands: 1, inferred: true},
		{in: "1 to 5 pm", first: schema.ClockRange{Start: 13 * 60, End: 17 * 60}, spans: []string{"1 to 5 pm"}, cands: 1, inferred: true},
		{in: "8:30 to 10:30", first: schema.ClockRange{Start: 8*60 + 30, End: 10*60 + 30}, spans: []string{"8:30 to 10:30"}, cands: 2, inferred: true},
		{in: "10 pm to midnight", first: schema.ClockRange{Start: 22 * 60, End: 24 * 60}, spans: []string{"10 pm to midnight"}, cands: 1},
		{in: "December 13 and 14"},
		{in: "Lane swim, 12:30 to 1 pm, and 8 to 9 pm.", first: schema.ClockRange{Start: 12*60 + 30, End: 13 * 60}, spans: []string{"12:30 to 1 pm", "8 to 9 pm"}, cands: 1, inferred: true},
		// the span takes the preposition that introduced the range; the
		// text is the range
		{in: "From 11 am to 2 pm, all drop-in programs are cancelled", first: schema.ClockRange{Start: 11 * 60, End: 14 * 60}, spans: []string{"From 11 am to 2 pm"}, text: "11 am to 2 pm", cands: 1},
		{in: "Saturdays and Sundays from 10 am to 5 pm", first: schema.ClockRange{Start: 10 * 60, End: 17 * 60}, spans: []string{"from 10 am to 5 pm"}, text: "10 am to 5 pm", cands: 1},
		// "and" joins a range only after "between"
		{in: "The 25 m pool is closed between 7:30 and 10:30 am.", first: schema.ClockRange{Start: 7*60 + 30, End: 10*60 + 30}, spans: []string{"between 7:30 and 10:30 am"}, text: "7:30 and 10:30 am", cands: 1, inferred: true},
		{in: "Lane swim at 7 and 8 pm"},
		{in: "Lane swim at 7 and 8 pm, 9 to 10 pm", first: schema.ClockRange{Start: 21 * 60, End: 22 * 60}, spans: []string{"9 to 10 pm"}, cands: 1, inferred: true},
	} {
		t.Run(tc.in, func(t *testing.T) {
			ms := findClockRanges(tc.in)
			if got := spanTexts(tc.in, ms); !slices.Equal(got, tc.spans) {
				t.Fatalf("spans = %q, want %q", got, tc.spans)
			}
			if len(ms) > 0 {
				m := ms[0]
				if len(m.Cands) != tc.cands {
					t.Errorf("cands = %v, want %d", m.Cands, tc.cands)
				}
				if m.Cands[0] != tc.first {
					t.Errorf("first = %v, want %v", m.Cands[0], tc.first)
				}
				if m.Inferred != tc.inferred {
					t.Errorf("inferred = %v, want %v", m.Inferred, tc.inferred)
				}
				want := tc.text
				if want == "" {
					want = strings.Join(strings.Fields(tc.spans[0]), " ")
				}
				if m.Text != want {
					t.Errorf("text = %q, want %q", m.Text, want)
				}
			}
		})
	}
}

func spanTexts(s string, ms []clockMention) []string {
	var out []string
	for _, m := range ms {
		out = append(out, s[m.Span.start:m.Span.end])
	}
	return out
}

func TestClocksAndKeywords(t *testing.T) {
	for in, want := range map[string]bool{
		"11:45 am to 12:45 pm":         true,
		"8 to 9 am, 10 to 11 am.":      true,
		"Noon 1 pm":                    false,
		"Lane swim, 8 to 9 am":         false,
		"8 to 9 am and 10 to 11 am":    true,
		"from 8 to 9 am":               true,
		"between 9 am and 4 pm":        true,
		"Friday, October 2, 8 to 9 am": false,
		// an effect keyword and no subject (Walter Baker's PD Day dates)
		"8:30 to 10 am, added":                    true,
		"8 to 9 am, cancelled due to maintenance": true,
		"8 am to 4 pm, facility hours":            false,
		"8 to 9 am, 25m pool only":                false,
		"added":                                   false,
	} {
		if got := clocksAndKeywords(in); got != want {
			t.Errorf("clocksAndKeywords(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestTokens(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"All drop-in skating and ice sports", "skate ice sports"},
		{"Aqua Lite", "aquafit lite"},
		{"Ringette (10 to 14 years)", "ringette 10 14 years"},
		{"The Groove Method®", "groove method"},
		{"All gymnasium programming", "gymnasium"},
	} {
		got := ""
		for i, tok := range tokens(tc.in) {
			if i > 0 {
				got += " "
			}
			got += tok
		}
		if got != tc.want {
			t.Errorf("tokens(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAmenity(t *testing.T) {
	for in, want := range map[string]bool{
		"hot tub":                  true,
		"roger sénécal arena":      true,
		"1 metre diving board":     true,
		"men's pool changeroom":    true,
		"lap pool heater broken":   true,
		"aquafit":                  false,
		"public skating":           false,
		"emergency cooling centre": true, // ends with a core noun
	} {
		if got := isAmenity(in); got != want {
			t.Errorf("isAmenity(%q) = %v, want %v", in, got, want)
		}
	}
	if got := amenityName("lap pool heater broken pool temperature is colder"); got != "lap pool" {
		t.Errorf("amenityName = %q, want %q", got, "lap pool")
	}
}

func TestSubjectIsFacility(t *testing.T) {
	for _, tc := range []struct {
		subject, fac string
		want         bool
	}{
		{"facility", "Anything", true},
		{"canterbury community center", "Canterbury Recreation Complex", true},
		{"baby pool", "Kanata Leisure Centre and Wave Pool", false},
		{"roger sénécal arena", "Bob MacQuarrie Recreation Complex - Orléans", false},
		{"rink", "Jim Tubman Chevrolet Rink", true},
		{"mooney's bay cross country ski centre", "Mooney's Bay Park", true},
	} {
		if got, _ := subjectIsFacility(tc.subject, tc.fac); got != tc.want {
			t.Errorf("subjectIsFacility(%q, %q) = %v, want %v", tc.subject, tc.fac, got, tc.want)
		}
	}
}

func TestFindSingleEnded(t *testing.T) {
	for _, tc := range []struct {
		in        string
		span      string // the text of the mention's span
		first     schema.ClockRange
		openStart bool
		openEnd   bool
		endEarly  bool
	}{
		{in: "The pool is closed until noon.", span: " until noon", first: schema.ClockRange{Start: 0, End: 720}, openStart: true},
		{in: "The hot tub and steam room is closed at 7:30 pm.", span: " at 7:30 pm.", first: schema.ClockRange{Start: 19*60 + 30, End: 1440}, openEnd: true},
		{in: "Public swim will end at 6 pm.", span: "will end at 6 pm.", first: schema.ClockRange{Start: 18 * 60, End: 1440}, openEnd: true, endEarly: true},
		{in: "The pool will open at 10 am.", span: " at 10 am.", first: schema.ClockRange{Start: 0, End: 10 * 60}, openStart: true},
		{in: "closed until further notice"},
		{in: "Lane swim, cancelled"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			sent := &sentence{src: tc.in}
			ms, _ := sent.claimSingleEnded()
			var want []string
			if tc.span != "" {
				want = []string{tc.span}
			}
			if got := spanTexts(tc.in, ms); !slices.Equal(got, want) {
				t.Fatalf("spans = %q, want %q", got, want)
			}
			if len(sent.spans) != len(ms) {
				t.Errorf("claimed %d spans for %d mentions", len(sent.spans), len(ms))
			}
			if len(ms) > 0 {
				m := ms[0]
				if m.Cands[0] != tc.first || m.OpenStart != tc.openStart || m.OpenEnd != tc.openEnd || m.EndEarly != tc.endEarly {
					t.Errorf("got %+v, want first=%v openStart=%v openEnd=%v endEarly=%v", m, tc.first, tc.openStart, tc.openEnd, tc.endEarly)
				}
			}
		})
	}
	// a time with no plausible reading yields no mention but is still
	// claimed, and is reported unread
	sent := &sentence{src: "The pool is closed until midnight."}
	if ms, unread := sent.claimSingleEnded(); len(ms) != 0 || !unread || len(sent.spans) != 1 || sent.spans[0] != (span{start: 18, end: 33, kind: spanSingle}) {
		t.Errorf("midnight: mentions %v, unread %v, spans %v", ms, unread, sent.spans)
	}
	// a bare 12 is noon or midnight: no reading either
	sent = &sentence{src: "The facility will close at 12."}
	if ms, unread := sent.claimSingleEnded(); len(ms) != 0 || !unread || len(sent.spans) != 1 {
		t.Errorf("bare 12: mentions %v, unread %v, spans %v", ms, unread, sent.spans)
	}
	// two mentions: each claimed before the next is looked for
	sent = &sentence{src: "The pool is closed until noon and will close at 8 pm."}
	if ms, unread := sent.claimSingleEnded(); len(ms) != 2 || unread || !ms[0].OpenStart || !ms[1].OpenEnd || len(sent.spans) != 2 {
		t.Errorf("two mentions: %+v, unread %v, spans %v", ms, unread, sent.spans)
	}
}

// TestSingleEndedAroundDays pins the one reading across a span: a
// single-ended mention written around a date span of whole days. Around any
// other date span nothing is read, and the clock stays unread.
func TestSingleEndedAroundDays(t *testing.T) {
	const date = "on Thursday, October 15"
	for _, tc := range []struct {
		in        string
		days      bool
		text      string // the mention's text; "" for no mention
		first     schema.ClockRange
		openStart bool
		endEarly  bool
		remainder string
		unread    bool
	}{
		{in: "The pool will be closed " + date + " until 3 pm.", days: true,
			text: "will be closed until 3 pm.", first: schema.ClockRange{Start: 0, End: 15 * 60}, openStart: true,
			remainder: "The pool will be closed"},
		{in: "The facility will close " + date + " at 4 pm.", days: true,
			text: "will close at 4 pm.", first: schema.ClockRange{Start: 16 * 60, End: 1440},
			remainder: "The facility will close"},
		{in: "The pool will open " + date + " at 10 am.", days: true,
			text: "will open at 10 am.", first: schema.ClockRange{Start: 0, End: 10 * 60}, openStart: true,
			remainder: "The pool will open"},
		{in: "Public swim will end " + date + " at 6 pm.", days: true,
			text: "will end at 6 pm.", first: schema.ClockRange{Start: 18 * 60, End: 1440}, endEarly: true,
			remainder: "Public swim"},
		// the mention in one segment is read there, not around the date
		{in: "The pool is closed until 3 pm " + date + ".", days: true,
			text: "closed until 3 pm", first: schema.ClockRange{Start: 0, End: 15 * 60}, openStart: true,
			remainder: "The pool is closed."},
		// not whole days: a range, an open end, a date with a clock of its own
		{in: "The pool will be closed " + date + " until 3 pm.", remainder: "The pool will be closed until 3 pm.", unread: true},
		// the keyword has to end at the date
		{in: "The pool is closed for maintenance " + date + " until 3 pm.", days: true,
			remainder: "The pool is closed for maintenance until 3 pm.", unread: true},
	} {
		t.Run(tc.in, func(t *testing.T) {
			sent := &sentence{src: tc.in}
			at := strings.Index(tc.in, date)
			sent.claim(span{start: at, end: at + len(date), kind: spanDate, days: tc.days})
			ms, _ := sent.claimSingleEnded()
			switch {
			case tc.text == "" && len(ms) != 0:
				t.Fatalf("mentions = %+v, want none", ms)
			case tc.text != "" && len(ms) != 1:
				t.Fatalf("mentions = %+v, want %q", ms, tc.text)
			case tc.text != "":
				m := ms[0]
				if m.Text != tc.text || m.Cands[0] != tc.first || m.OpenStart != tc.openStart || m.OpenEnd != !tc.openStart || m.EndEarly != tc.endEarly {
					t.Errorf("got %+v, want text=%q first=%v openStart=%v endEarly=%v", m, tc.text, tc.first, tc.openStart, tc.endEarly)
				}
			}
			if got := sent.remainder(); got != tc.remainder {
				t.Errorf("remainder = %q, want %q", got, tc.remainder)
			}
			if got := sent.unreadClock(); got != tc.unread {
				t.Errorf("unreadClock = %v, want %v", got, tc.unread)
			}
		})
	}
}

// TestUnreadClock pins what counts as a clock time the finders left: it
// needs minutes, a meridiem, noon or midnight, outside every span.
func TestUnreadClock(t *testing.T) {
	for in, want := range map[string]bool{
		"Lane swim, 3:30 pm, cancelled":                                true,
		"Roller skating, 6:15 and 7:20 pm, cancelled":                  true,
		"Lane swim at 7 and 8 pm, cancelled":                           true,
		"Aquafit, noon, cancelled":                                     true,
		"The main pool is closed today until 12:30 pm":                 true,
		"The facility will close at 4:30 pm and reopen at noon":        true,
		"Public Swim now 12:30":                                        true,
		"Lane swim, 3:30 to 4:30 pm, cancelled":                        false,
		"Public swim, 1 to 3 pm, 25m pool only":                        false,
		"The pool is closed until noon.":                               false,
		"The hot tub and steam room will close at 7:30 pm.":            false,
		"Pick-up hockey 50+, cancelled":                                false,
		"Squash courts 3 and 4 are closed until further notice.":       false,
		"Volleyball family - (8 to 14 years old with guardian), added": false,
		"All afternoon programs are cancelled.":                        false,
		"December 13 and 14":                                           false,
	} {
		sent := &sentence{src: in}
		sent.claimClockRanges()
		sent.claimSingleEnded()
		if got := sent.unreadClock(); got != want {
			t.Errorf("unreadClock(%q) = %v, want %v (remainder %q)", in, got, want, sent.remainder())
		}
	}
}

// TestStartTimes pins what claimStartTimes takes: a comma clause after the
// subject that is nothing but clock times, each with its readings, and the
// clause out of the remainder. A time written any other way is left for
// unreadClock.
func TestStartTimes(t *testing.T) {
	for _, tc := range []struct {
		in        string
		want      string // "text=minutes|minutes", space separated; "" for none
		remainder string
	}{
		{"Lane swim, 3:30 pm, cancelled", "3:30 pm=930", "Lane swim,, cancelled"},
		{"Roller skating, 6:15 and 7:20 pm, cancelled", "6:15=375|1095 7:20 pm=1160", "Roller skating,, cancelled"},
		{"Aquafit, 8:30 am and 7:30 pm, cancelled", "8:30 am=510 7:30 pm=1170", "Aquafit,, cancelled"},
		{"Aquafit - Combo, 8:30 and 9:30 am, cancelled", "8:30=510|1230 9:30 am=570", "Aquafit - Combo,, cancelled"},
		{"Aquafit, noon, cancelled", "noon=720", "Aquafit,, cancelled"},
		{"Strength, 9 am.", "9 am=540", "Strength,"},
		// not a clause of its own, or nothing before it
		{"Lane swim at 7 and 8 pm, cancelled", "", "Lane swim at 7 and 8 pm, cancelled"},
		{"3:30 pm, Lane swim, cancelled", "", "3:30 pm, Lane swim, cancelled"},
		// numbers that are not clock times
		{"Squash courts 1, 2 and 4, closed", "", "Squash courts 1, 2 and 4, closed"},
		{"Hockey, 50+, cancelled", "", "Hockey, 50+, cancelled"},
		// a range is the range finder's
		{"Public swim, 1 to 3 pm, 25m pool only", "", "Public swim,, 25m pool only"},
	} {
		sent := &sentence{src: tc.in}
		sent.claimClockRanges()
		sent.claimSingleEnded()
		var got []string
		for _, m := range sent.claimStartTimes() {
			var cs []string
			for _, c := range m.Cands {
				cs = append(cs, strconv.Itoa(c))
			}
			got = append(got, m.Text+"="+strings.Join(cs, "|"))
		}
		if g := strings.Join(got, " "); g != tc.want {
			t.Errorf("claimStartTimes(%q) = %q, want %q", tc.in, g, tc.want)
		}
		if r := sent.remainder(); r != tc.remainder {
			t.Errorf("remainder(%q) = %q, want %q", tc.in, r, tc.remainder)
		}
	}
}

func TestSplitSentences(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
	}{
		{"The 25 m pool is closed between 7:30 and 10:30 am. Lane swim, 7:30 to 8:30 am, cancelled", 2},
		{"Lap pool heater broken. Pool temperature is colder than normal until further notice.", 2},
		{"Lane swim, 11 am to 3 pm, cancelled", 1},
		{"See Winter Break schedule.", 1},
		{"Open 9 a.m. Monday", 1}, // abbreviation must not split
	} {
		if got := splitSentences(tc.in); len(got) != tc.want {
			t.Errorf("splitSentences(%q) = %q, want %d parts", tc.in, got, tc.want)
		}
	}
}

func TestDlLE1(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"baddminton", "badminton", true},
		{"therapuetic", "therapeutic", true}, // transposition
		{"badminton", "badminton", true},
		{"skating", "swimming", false},
		{"swim", "swims", true},
	} {
		if got := dlLE1(tc.a, tc.b); got != tc.want {
			t.Errorf("dlLE1(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
