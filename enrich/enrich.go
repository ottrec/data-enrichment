// Package enrich derives structured schedule-change/special-hours records
// from the freeform HTML fields of an ottrec dataset version. It is
// deliberately conservative: effect flags are only set when backed by a
// trigger word, and anything short of certain carries an ambiguity marker
// instead of a guess (see notes/approaches.md). Every fragment of source
// text is accounted for by exactly one output object.
package enrich

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	epb "github.com/ottrec/data-enrichment/schema"
	"github.com/ottrec/scraper/schema"
	"github.com/ottrec/website/pkg/ottrecidx"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Ambiguity markers beyond the date/clock ones.
const (
	ambActivityUnmatched    = "activity-unmatched"
	ambActivityMultiple     = "activity-multiple-candidates"
	ambClassUnmatched       = "class-unmatched"
	ambPartUnmatched        = "closed-part-unmatched"
	ambNoSlotOverlap        = "no-slot-overlap"
	ambAddedScheduled       = "added-time-already-scheduled"
	ambTimeDisambiguated    = "activity-time-disambiguated"
	ambHeadUnparsed         = "head-unparsed"
	ambDateOnlyItem         = "date-only-item"
	ambNoSubject            = "no-subject"
	ambHoursContext         = "hours-context-unknown"
	ambPossibleActivityTime = "possible-activity-time"
	ambFreeformItem         = "freeform-item"
	ambDateOutsideSched     = "date-outside-schedule"
	ambActivityTypo         = "activity-typo-match"
	ambActivityNarrowed     = "activity-narrowed-to-amenity"
	ambOtherGroup           = "matched-other-group"
	ambClassTitlePartial    = "class-title-partial"
	ambClassVocabulary      = "class-matched-by-vocabulary"
	ambSkateWidened         = "skating-widened-to-window"
	ambDogSwim              = "dog-swim-session"
	// a facility closure with an exception ("except for programs and
	// special events"): the facility may be closed to visitors and open for
	// its programs, so the closure warns rather than cancels
	ambFacilityExceptPrograms = "facility-except-programs"
	// the notice's date is the list item before it, which carries only a
	// date ("<li>Monday, December 21 to Friday, January 1</li><li>The
	// facility is closed and all programs cancelled.</li>"): the city's
	// markup puts the two side by side, and the parser reads the first as
	// the head of the second
	ambDateFromSibling = "date-from-sibling"
	// the notice's effect word is in the heading it is under ("Holiday
	// skates added" over "Family Skate, 1 to 1:50 pm"), not in its own text
	ambEffectFromHeading = "effect-from-heading"
)

// allMarkers is every ambiguity marker the parser can emit. enrichidx's
// policy table and the corpus properties are checked against it, so a new
// marker comes with a decision about what it costs the consumer.
var allMarkers = []string{
	ambDateUnparsed, ambDateGarbled, ambWeekdayMismatch, ambYearUnconfirmed,
	ambYearAmbiguous, ambDateRangeInvalid, ambDateMonthOnly, ambDateEndUnstated, ambDateEndApprox,
	ambMeridiemInferred, ambMeridiemAmbiguous, ambTimeUnparsed, ambTimeStartOnly,
	ambActivityUnmatched, ambActivityMultiple, ambClassUnmatched, ambPartUnmatched,
	ambNoSlotOverlap, ambAddedScheduled, ambTimeDisambiguated, ambHeadUnparsed,
	ambDateOnlyItem, ambNoSubject, ambHoursContext, ambPossibleActivityTime,
	ambFreeformItem, ambDateOutsideSched, ambActivityTypo, ambActivityNarrowed,
	ambOtherGroup, ambClassTitlePartial, ambClassVocabulary, ambSkateWidened,
	ambDogSwim, ambFacilityExceptPrograms, ambDateFromSibling, ambEffectFromHeading,
}

// Markers returns every ambiguity marker the parser can emit.
func Markers() []string { return slices.Clone(allMarkers) }

const producedByParser = "parser"

// BlockHash returns the identifier used in Object.block_hash for a source
// block's HTML, so consumers can key objects back to the blocks they came
// from.
func BlockHash(blockHTML string) string {
	sum := sha256.Sum256([]byte(blockHTML))
	return hex.EncodeToString(sum[:8])
}

// sessKey identifies one concrete session: a date plus clock range, and
// the group and raw activity label of the schedule slot it came from ("" for
// an added time, which no slot produced).
type sessKey struct {
	date         schema.Date // full YYYYMMDDW date
	start, end   int         // minutes from midnight
	group, label string
}

// rec is one extracted fragment before placement.
type rec struct {
	kind        string // notice | unparsed | ignored
	reason      string
	n           notice
	blockHash   string
	seq         int
	off         [2]int
	id          string
	sessions    []sessKey
	novel       bool
	sources     []string
	duplicateOf []string
}

// builder accumulates the output while a version is processed; EnrichVersion
// converts it to the protobuf Output at the end.
type builder struct {
	Objects    []*epb.Object
	Facilities []*epb.Facility
	Stats      map[string]int
}

// EnrichVersion builds the enrichment output for one dataset version.
func EnrichVersion(version string, data ottrecidx.DataRef) *epb.Output {
	out := &builder{Stats: map[string]int{}}
	var names []string
	for fac := range data.Facilities() {
		names = append(names, fac.GetName())
	}
	others := otherFacilities(names)
	for fac := range data.Facilities() {
		fc := &facCtx{out: out, fac: fac, others: others}
		fc.anchor = fac.GetSourceDate()
		if fc.anchor.IsZero() {
			fc.anchor = data.Index().Updated()
		}
		for grp := range fac.ScheduleGroups() {
			fc.matchers = append(fc.matchers, newGroupMatcher(grp))
		}
		for _, m := range fc.matchers {
			fc.processBlock(m.grp.GetScheduleChangesHTML(), "schedule_changes", m)
		}
		fc.processBlock(fac.GetSpecialHoursHTML(), "special_hours", nil)
		fc.processBlock(fac.GetNotificationsHTML(), "notifications", nil)
		fc.confirmCopies()
		fc.collapse()
		fc.place()
	}
	stats := make(map[string]int32, len(out.Stats))
	for k, v := range out.Stats {
		stats[k] = int32(v)
	}
	return epb.Output_builder{
		Version:    version,
		Generated:  timestamppb.New(time.Now()),
		Objects:    out.Objects,
		Facilities: out.Facilities,
		Stats:      stats,
	}.Build()
}

type facCtx struct {
	out      *builder
	fac      ottrecidx.FacilityRef
	anchor   time.Time
	matchers []*groupMatcher
	others   []otherFacility // every facility of the version, for subjects naming one
	recs     []rec
}

type blockCtx struct {
	*facCtx
	grp       *groupMatcher // nil for facility-level sources
	source    string
	blockHash string
	seq       int
}

// add appends one extracted fragment, assigning its sequence and id.
func (b *blockCtx) add(kind, reason string, n notice, off [2]int, sessions []sessKey, novel bool) {
	n.Source = b.source
	if b.grp != nil {
		n.Group = b.grp.label
	}
	r := rec{
		kind: kind, reason: reason, n: n,
		blockHash: b.blockHash, seq: b.seq, off: off,
		sessions: sessions, novel: novel,
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%d", b.fac.GetName(), n.Group, b.blockHash, b.seq))
	r.id = hex.EncodeToString(sum[:6])
	b.seq++
	b.out.Stats["object/"+kind]++
	if reason != "" {
		b.out.Stats["object/"+kind+"/"+reason]++
	}
	b.recs = append(b.recs, r)
}

func (b *blockCtx) addIgnored(reason, text, html string, off [2]int, st *walkState, ambig []string) {
	b.add("ignored", reason, notice{
		Section: st.section, RawText: text, RawHTML: html, Ambiguities: ambig,
	}, off, nil, false)
}

// walkState is the running context while walking a block's parts.
type walkState struct {
	section string
	// sectionKw is the effect keyword the section's heading ends with
	// ("Holiday skates added"), which the dated, timed items under it that
	// state no effect of their own take
	sectionKw string
	head      *dateSpec
	headRaw   string
	// closureContext is set by an intro line like "The facility is not
	// available on the following dates ...:" so bare date items that follow
	// inherit the closure instead of looking like hours.
	closureContext bool
}

func (fc *facCtx) processBlock(blockHTML, source string, grp *groupMatcher) {
	if strings.TrimSpace(blockHTML) == "" {
		return
	}
	fc.out.Stats["block/"+source]++
	b := &blockCtx{facCtx: fc, grp: grp, source: source, blockHash: BlockHash(blockHTML)}
	parts, ok := splitBlock(blockHTML)
	if !ok {
		b.add("unparsed", "parse-error", notice{RawHTML: blockHTML, RawText: normText(blockHTML)}, [2]int{0, len(blockHTML)}, nil, false)
		return
	}
	st := &walkState{}
	for _, part := range parts {
		switch part.Kind {
		case "heading":
			st.section = part.Text
			st.head, st.headRaw = nil, ""
			st.closureContext = false
			st.sectionKw = ""
			if m := headingKwRe.FindStringSubmatch(part.Text); m != nil {
				st.sectionKw = strings.ToLower(m[1])
			}
			// a heading can itself be the date context ("Wednesday, July 1",
			// "Notice: December 5")
			ht := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(part.Text, "Notice:"), "Notice"))
			if spec, rest, ok := parseLeadingDate(ht, fc.anchor); ok && restIsTrivial(rest) {
				st.head, st.headRaw = &spec, part.Text
			}
			b.addIgnored("heading", part.Text, part.HTML, part.Off, st, nil)
		case "para":
			for line := range strings.SplitSeq(part.Text, "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				r := b.read(line)
				if r.dateOnly() {
					st.head, st.headRaw = r.spec, line
					b.addIgnored("date-context", line, part.HTML, part.Off, st, nil)
					continue
				}
				b.processItem(st, r, "", part.HTML, part.Off, part.Links, nil)
			}
		case "list":
			b.resolve(st, b.flatten(part.Items))
			st.closureContext = false
		}
	}
}

// reading is what the walk knows about one line before the sentence parser
// sees it: a date alone (spec), a date with a rest that is a bare clock
// (spec and clock) or a statement (spec and stmt), a garbled date
// (garbled), a bare clock (clock), or a statement (stmt). A clock with an
// effect keyword and no subject ("8:30 to 10 am, added") is a clock: it
// says when and what, and the statement above it says of what. rest is what the
// sentence parser reads: what followed the date, as written, or the line
// itself when no date led it.
type reading struct {
	text    string    // the line as written
	spec    *dateSpec // its leading date, when one parsed
	rest    string    // the line after its leading date, as written
	garbled []string  // the markers of a date-like line that did not parse
	clock   string    // the rest after any date, when it is nothing but clock ranges and effect keywords
	stmt    string    // the rest after any date, otherwise
}

// dateOnly reports whether the line was only a date.
func (r reading) dateOnly() bool { return r.spec != nil && r.clock == "" && r.stmt == "" }

// read classifies one line with the walk-level parsers; processItem takes
// the reading, so the line's date is parsed once.
func (b *blockCtx) read(line string) reading {
	r := reading{text: line, rest: line}
	spec, rest, ok := parseLeadingDate(line, b.anchor)
	switch {
	case ok && restIsTrivial(rest):
		r.spec, r.rest = &spec, rest
		return r
	case ok:
		r.spec, r.rest = &spec, rest
		rest = strings.Trim(rest, " .,")
	case len(spec.Ambig) > 0:
		r.garbled = spec.Ambig
		return r
	default:
		rest = strings.TrimSpace(line)
	}
	if clocksAndKeywords(rest) {
		r.clock = rest
	} else {
		r.stmt = rest
	}
	return r
}

type unitKind uint8

const (
	uContext unitKind = iota // a date, or a garbled date, with lines under it: dates them, is no item itself
	uHead                    // a statement with lines under it
	uItem                    // a date carrying more than the date, with lines under it: an item of its own that also dates them
	uLeaf                    // a line with nothing under it
)

// unit is one line of a list after flattening: its reading, the unit it
// sits under, and what the walk decided for it. A unit's context is the
// chain of its parents, which precede it; resolve reads the units in order
// and nothing else.
type unit struct {
	kind   unitKind
	r      reading
	html   string // the <li>'s HTML; empty for a context with children, whose lines carry their own
	off    [2]int
	links  []anchor
	parent int  // the enclosing unit, -1 at the top of the list
	first  bool // the first line of its <li>; a <br> line is not
	// a head: a leaf below completes it, or its children are only
	// cross-references. A dated statement (uItem) is completed by a clock
	// right under it, and is then no item of its own.
	completed, supp bool
	// a leaf: it completes the statement at stmt, and completeHead emits it
	// with that head (a bare date among the head's own children)
	completes, withHead bool
	stmt                int
	// a leaf <li> carrying only a date, made the context of the statement
	// leaves after it in its list (datesSiblings)
	sibling bool
	// a context made of several date lines (mergeDateLines): the date text
	// its lines inherit, where a context of one line gives its text
	dateText string
}

// statement is the text a completing leaf reads with: a head's line, or
// what followed a dated head's date.
func (u *unit) statement() string {
	if u.kind == uItem {
		return u.r.stmt
	}
	return u.r.text
}

// flatten turns a list's <li> tree into units in document order and
// decides what completes what. The rule: a statement with lines under it
// is a context for everything under it, through any number of date
// contexts; a leaf carrying only a date, only a clock, or a date and a
// clock completes the nearest statement above it; a leaf with a statement
// of its own is an item of its own under whatever date it inherits; a head
// nothing completes is an item marked head-unparsed, unless its children
// are only cross-references. A pure function of the list and the anchor;
// the li/* stats count what it found.
func (b *blockCtx) flatten(items []liNode) []unit {
	var units []unit
	var leaves []int // the first item line of each leaf <li>
	var walk func(items []liNode, parent int)
	walk = func(items []liNode, parent int) {
		for _, li := range items {
			lines := splitLines(li.Head)
			if len(lines) == 0 {
				// nothing of its own: its list is its parent's
				b.out.Stats["li/headless"]++
				walk(li.Items, parent)
				continue
			}
			idx := len(units)
			r := b.read(lines[0])
			u := unit{r: r, html: li.HeadHTML, off: li.Off, links: li.Links, parent: parent, first: true, stmt: -1}
			if len(li.Items) == 0 && !b.clocksUnderStmt(r, lines[1:]) {
				// a leaf: its lines are items. A line that is only a date
				// dates the lines after it, up to the next such line
				// ("date<br>item<br>item", "date<br>item<br>date<br>item"),
				// and date lines in a row date them together. Date lines
				// with no other line after them are items. A statement
				// whose other lines are all clocks is not a leaf: it takes
				// the path of an <li> with a list under it
				rs := make([]reading, len(lines))
				rs[0] = r
				for k := 1; k < len(lines); k++ {
					rs[k] = b.read(lines[k])
				}
				p, first, leaf := parent, true, false
				add := func(kind unitKind, r reading, parent int, dateText string) int {
					units = append(units, unit{kind: kind, r: r, html: li.HeadHTML, off: li.Off, links: li.Links, parent: parent, first: first, stmt: -1, dateText: dateText})
					first = false
					return len(units) - 1
				}
				item := func(r reading) {
					if i := add(uLeaf, r, p, ""); !leaf {
						leaves, leaf = append(leaves, i), true
					}
				}
				for k := 0; k < len(rs); {
					m := k
					for m < len(rs) && rs[m].dateOnly() {
						m++
					}
					if m == k || m == len(rs) {
						// not a date, or dates to the end of the <li>
						for m = max(m, k+1); k < m; k++ {
							item(rs[k])
						}
						continue
					}
					run := rs[k:m]
					ctx, dateText := run[len(run)-1], ""
					if merged, ok := mergeDateLines(run); ok {
						ctx, dateText = merged, merged.spec.Raw
					} else {
						// a range among them: a spec holds one form, so
						// the last line dates what follows and the others
						// are dates with nothing said about them
						for _, r := range run[:len(run)-1] {
							item(r)
						}
					}
					b.out.Stats["li/leaf-date-line"]++
					p = add(uContext, ctx, parent, dateText)
					k = m
				}
				continue
			}
			switch {
			case r.dateOnly():
				b.out.Stats["li/date-head"]++
				u.kind, u.html = uContext, ""
			case r.spec != nil:
				// "Sunday, August 23, 5 to 6 pm", "Monday, July 27 to
				// Friday, July 31, between 9 am and 4 pm": an item whose
				// date still reaches the children, so a child cancellation
				// does not go undated
				b.out.Stats["li/dated-head-item"]++
				u.kind = uItem
			case r.garbled != nil:
				b.out.Stats["li/garbled-head"]++
				u.kind, u.html = uContext, ""
			default:
				u.kind, u.supp = uHead, allSupplementary(li.Items)
			}
			units = append(units, u)
			for _, line := range lines[1:] {
				units = append(units, unit{kind: uLeaf, r: b.read(line), html: li.HeadHTML, off: li.Off, links: li.Links, parent: idx, stmt: -1})
			}
			walk(li.Items, idx)
		}
	}
	walk(items, -1)

	for i := range units {
		u := &units[i]
		if u.kind != uLeaf || !(u.r.dateOnly() || u.r.clock != "") {
			continue
		}
		h := nearestStmt(units, i)
		if h < 0 {
			continue
		}
		u.completes, u.stmt = true, h
		switch {
		case units[h].kind == uHead:
			units[h].completed = true
			u.withHead = u.r.dateOnly() && u.parent == h
		case u.r.spec == nil && u.parent == h:
			// a clock right under a dated statement times it on its date
			// ("Thursday, October 8, Lane Swim cancelled" over "3:30 to
			// 4:30 pm"), so the statement is not the whole day's as well.
			// A leaf with a date of its own, or under another date, is a
			// second notice, and the dated statement keeps its day.
			units[h].completed = true
		}
	}

	b.datesSiblings(units)

	// li/head-dates counts a statement completed by a date-led leaf (the
	// inverted form, bare date or date and clock), li/head-dated-times and
	// li/head-times one completed by a date and clock or a bare clock, and
	// li/head-nested one completed through a date context; a statement
	// counts once per key. li/leaf counts a leaf <li> that is an item of
	// its own.
	type perStmt struct {
		h   int
		key string
	}
	counted := map[perStmt]bool{}
	count := func(h int, key string) {
		if k := (perStmt{h, key}); !counted[k] {
			counted[k] = true
			b.out.Stats[key]++
		}
	}
	for i := range units {
		u := &units[i]
		switch {
		case u.kind == uHead && !u.completed && u.supp:
			b.out.Stats["li/head-supplementary"]++
		case u.kind == uHead && !u.completed:
			b.out.Stats["li/head-unparsed"]++
		case u.completes:
			if u.r.spec != nil {
				count(u.stmt, "li/head-dates")
			}
			switch {
			case u.r.clock == "":
			case u.r.spec != nil:
				count(u.stmt, "li/head-dated-times")
			default:
				count(u.stmt, "li/head-times")
			}
			if u.parent != u.stmt {
				count(u.stmt, "li/head-nested")
			}
		}
	}
	for _, i := range leaves {
		if !units[i].completes && !units[i].sibling {
			b.out.Stats["li/leaf"]++
		}
	}
	return units
}

// mergeDateLines makes one reading of date lines written in a row
// ("Saturday, August 8<br>Sunday, August 9"), which date the lines after
// them together: the lines as posted, and one spec with every date. Only
// enumerated dates merge; ok is false for a single line and when a line is
// a range, a weekday set or an open end.
func mergeDateLines(run []reading) (reading, bool) {
	if len(run) < 2 {
		return reading{}, false
	}
	var texts, raws []string
	var spec dateSpec
	for _, r := range run {
		if !r.spec.wholeDays() {
			return reading{}, false
		}
		texts, raws = append(texts, r.text), append(raws, r.spec.Raw)
		spec.Dates = append(spec.Dates, r.spec.Dates...)
		spec.Ambig = append(spec.Ambig, r.spec.Ambig...)
	}
	spec.Raw = strings.Join(raws, " ")
	return reading{text: strings.Join(texts, "\n"), spec: &spec}, true
}

// clocksUnderStmt reports whether the first line of an <li> with no list
// under it is a statement and every line after it a clock, with or without
// a date ("Pickleball cancelled:<br>11:45 am to 12:45 pm"). The <br> lines
// then complete the statement as the items of a nested list would; read as
// its siblings they leave it an item of its own, with no clock.
func (b *blockCtx) clocksUnderStmt(first reading, rest []string) bool {
	if first.stmt == "" || len(rest) == 0 {
		return false
	}
	for _, line := range rest {
		if b.read(line).clock == "" {
			return false
		}
	}
	return true
}

// datesSiblings makes a leaf <li> carrying only a date the context of the
// statement leaves after it in its list. The city writes a date head and
// its statement as two items of one list ("<li>Monday, December 21 to
// Friday, January 1</li><li>The facility is closed and all programs
// cancelled.</li>") where it means the second under the first; alone, the
// date says nothing (date-only-item) and the statement has no date. Only a
// date completing no statement above it does this, and it takes the leaves
// up to the first one that is not a plain statement: one with a date of its
// own, leading or written into the sentence, a bare clock, or an <li> with
// a list under it. The leaves become its children, so they inherit the date
// as under any date context, marked date-from-sibling. With no such leaf
// after it the date stays the item it was. li/date-sibling counts them.
func (b *blockCtx) datesSiblings(units []unit) {
	for i := range units {
		u := &units[i]
		if u.kind != uLeaf || !u.first || !u.r.dateOnly() || u.completes {
			continue
		}
		for j := i + 1; j < len(units); j++ {
			v := &units[j]
			if v.kind != uLeaf || v.parent != u.parent || v.r.spec != nil || v.r.garbled != nil || v.r.stmt == "" {
				break
			}
			if _, _, ok := findEmbeddedDate(v.r.stmt, b.anchor); ok {
				break
			}
			v.parent = i
			u.sibling = true
		}
		if u.sibling {
			u.kind = uContext
			b.out.Stats["li/date-sibling"]++
		}
	}
}

// nearestStmt is the statement a leaf at i would complete: the nearest
// head or dated head above it, looked for through date contexts only, when
// it has a statement to complete (a dated head whose rest is a clock has
// none). -1 when there is none. Parents precede their children, so each
// step goes strictly up and the walk ends.
func nearestStmt(units []unit, i int) int {
	prev := i
	for p := units[i].parent; p >= 0 && p < prev; prev, p = p, units[p].parent {
		switch units[p].kind {
		case uContext:
			continue
		case uHead:
			return p
		case uItem:
			if units[p].r.stmt != "" {
				return p
			}
		}
		return -1
	}
	return -1
}

// resolve emits the units in order. A unit's state is a copy of its
// parent's, so a date context reaches everything under it and nothing
// beside it; the lines of one <li> share a state, so a closure context set
// by one reaches the <br> lines after it.
func (b *blockCtx) resolve(st *walkState, units []unit) {
	states := make([]*walkState, len(units))
	for i := range units {
		u := &units[i]
		var s *walkState
		switch {
		case !u.first:
			s = states[i-1]
		case u.parent < 0:
			s = &walkState{}
			*s = *st
		default:
			s = &walkState{}
			*s = *states[u.parent]
		}
		states[i] = s
		switch u.kind {
		case uContext:
			if u.sibling && (s.closureContext || strings.Contains(foldText(s.section), "closure")) {
				// a date under a closure intro is a closure of its own, and
				// the leaves after it are not under it
				b.processItem(s, u.r, "", u.html, u.off, u.links, nil)
				continue
			}
			switch {
			case u.r.garbled != nil:
				// children still get the head text, marked
				s.head = &dateSpec{Ambig: u.r.garbled}
			case u.sibling:
				spec := *u.r.spec
				spec.Ambig = append(slices.Clone(spec.Ambig), ambDateFromSibling)
				s.head = &spec
			default:
				s.head = u.r.spec
			}
			s.headRaw = u.r.text
			if u.dateText != "" {
				s.headRaw = u.dateText
			}
			b.addIgnored("date-context", u.r.text, u.html, u.off, s, u.r.garbled)
		case uItem:
			if !u.completed {
				b.processItem(s, u.r, "", u.html, u.off, u.links, nil)
			}
			s.head, s.headRaw = u.r.spec, u.r.spec.Raw
		case uHead:
			if u.completed {
				b.completeHead(s, units, i)
				continue
			}
			// "See Outdoor Pools for more information.", "Details: Outdoor
			// pools" under a head make it a complete item, not an
			// unrecognized one; the children land wherever they land
			amb := []string{ambHeadUnparsed}
			if u.supp {
				amb = nil
			}
			b.processItem(s, u.r, "", u.html, u.off, u.links, amb)
		case uLeaf:
			switch {
			case u.withHead:
				// emitted by completeHead
			case u.completes:
				b.complete(s, &units[u.stmt], u)
			default:
				b.processItem(s, u.r, "", u.html, u.off, u.links, nil)
			}
		}
	}
}

// completeHead emits a statement head its children complete, in the order
// the inverted form always had ("The facility is closed, and all programs
// cancelled:" over dates): each bare date child as a date context, then
// the statement once per range child and once for all the single date
// children together. A To-only child ("Until August 21"), a weekday set
// and an open end are ranges here, one notice each. Each notice keeps the
// head's line as its text and reads it as withStmt gives it, so
// "Pickleball cancelled:" over a bare date is a cancellation. Clock
// children, and dates nested deeper, are emitted when the walk reaches them
// (complete).
func (b *blockCtx) completeHead(s *walkState, units []unit, h int) {
	var singles dateSpec
	var specs []dateSpec
	for j := h + 1; j < len(units); j++ {
		u := &units[j]
		if !u.withHead || u.stmt != h {
			continue
		}
		b.addIgnored("date-context", u.r.text, u.html, u.off, s, nil)
		spec := *u.r.spec
		if spec.wholeDays() {
			singles.Dates = append(singles.Dates, spec.Dates...)
			singles.Ambig = append(singles.Ambig, spec.Ambig...)
			singles.Raw = strings.TrimSpace(singles.Raw + " " + spec.Raw)
			continue
		}
		specs = append(specs, spec)
	}
	if !singles.empty() {
		specs = append(specs, singles)
	}
	head := &units[h]
	for i := range specs {
		local := *s
		local.head, local.headRaw = &specs[i], specs[i].Raw
		b.processItem(&local, head.r, withStmt(head.statement(), ""), head.html, head.off, head.links, nil)
	}
}

// complete emits a leaf that completes the statement above it. A clock
// times the statement: "Pickleball cancelled:" over "11:45 am to 12:45 pm"
// is posted as the two lines and reads "Pickleball cancelled, 11:45 am to
// 12:45 pm", under the leaf's own date when it carries one ("PD Day Public
// Swim" over "Friday, October 2, 8:30 to 10 am") and the inherited one
// otherwise. Its HTML is the statement's <li>, which contains the leaf. A
// bare date below the head's own children dates the statement as
// completeHead does.
func (b *blockCtx) complete(s *walkState, stmt, u *unit) {
	if u.r.dateOnly() {
		b.addIgnored("date-context", u.r.text, u.html, u.off, s, nil)
		s.head, s.headRaw = u.r.spec, u.r.spec.Raw
		b.processItem(s, stmt.r, withStmt(stmt.statement(), ""), stmt.html, stmt.off, stmt.links, nil)
		return
	}
	if u.r.spec != nil {
		s.head, s.headRaw = u.r.spec, u.r.spec.Raw
	}
	// the two lines as posted are the text; the composed sentence is what is read
	b.processItem(s, reading{text: stmt.r.text + "\n" + u.r.text}, withStmt(stmt.statement(), u.r.clock), stmt.html, stmt.off, append(slices.Clone(stmt.links), u.links...), nil)
}

// withStmt is the sentence a completion reads as: the statement without
// its trailing colon, which the keyword rules do not read past, then a
// comma and the leaf's clock when it has one. The one place the parser
// reads a sentence the city did not write.
func withStmt(stmt, clock string) string {
	s := strings.TrimRight(strings.TrimSpace(stmt), ":")
	if clock == "" {
		return s
	}
	return s + ", " + clock
}

// supplementaryRe matches a child that only points somewhere else.
var supplementaryRe = regexp.MustCompile(`(?i)^(?:see|details:?|more information|for more information)\b`)

// allSupplementary reports whether every child is a bare cross-reference with
// a link and no nested list of its own.
func allSupplementary(items []liNode) bool {
	if len(items) == 0 {
		return false
	}
	for _, sub := range items {
		if len(sub.Items) > 0 || len(sub.Links) == 0 ||
			!supplementaryRe.MatchString(strings.TrimSpace(sub.Head)) {
			return false
		}
	}
	return true
}

func splitLines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// collapse folds special_hours notices that duplicate a group's
// schedule_changes notice into ignored/duplicate stubs pointing at the
// surviving objects, which gain "special_hours" in Sources.
func (fc *facCtx) collapse() {
	groupKeys := map[string][]*rec{}
	for i := range fc.recs {
		r := &fc.recs[i]
		if r.kind == "notice" && r.n.Source == "schedule_changes" {
			k := dedupeKey(&r.n)
			groupKeys[k] = append(groupKeys[k], r)
		}
	}
	if len(groupKeys) == 0 {
		return
	}
	for i := range fc.recs {
		r := &fc.recs[i]
		if r.kind != "notice" || r.n.Source != "special_hours" {
			continue
		}
		survivors, ok := groupKeys[dedupeKey(&r.n)]
		if !ok {
			continue
		}
		if !fc.coveredBy(&r.n, survivors) {
			fc.out.Stats["dedupe/special-uncovered"]++
			continue
		}
		r.kind = "ignored"
		r.reason = "duplicate"
		r.sessions = nil
		for _, s := range survivors {
			r.duplicateOf = append(r.duplicateOf, s.id)
			if !slices.Contains(s.sources, "special_hours") {
				s.sources = []string{"schedule_changes", "special_hours"}
			}
		}
		fc.out.Stats["dedupe/special-duplicates-changes"]++
		fc.out.Stats["object/notice"]--
		fc.out.Stats["object/ignored"]++
		fc.out.Stats["object/ignored/duplicate"]++
	}
}

// confirmCopies drops matched-other-group from a schedule_changes notice
// naming activities of its own group and of sibling groups, when each of those
// siblings carries a copy of it. Sandy Hill Arena posts "Family skating,
// public skating and figure skating, cancelled" under skating and under ice
// sports: each copy alone has a part it matched in the other group, and
// between them every activity is named by a notice posted under its own
// group. A copy has the same dedupeKey, so the same dates, effects, activities
// and time. A notice whose every part is another group's (a wrong-group
// posting) keeps the marker.
func (fc *facCtx) confirmCopies() {
	split := func(r *rec) bool {
		return r.kind == "notice" && r.n.Source == "schedule_changes" && r.n.Group != "" &&
			r.n.Scope.Level == "activity" && r.n.Scope.MatchQuality != matchMultiple
	}
	posted := map[string][]string{} // dedupeKey to the groups it is posted under
	for i := range fc.recs {
		if r := &fc.recs[i]; split(r) {
			k := dedupeKey(&r.n)
			posted[k] = append(posted[k], r.n.Group)
		}
	}
	for i := range fc.recs {
		r := &fc.recs[i]
		if !split(r) || !slices.Contains(r.n.Ambiguities, ambOtherGroup) || !slices.Contains(r.n.Scope.Groups, r.n.Group) {
			continue
		}
		have := posted[dedupeKey(&r.n)]
		if slices.ContainsFunc(r.n.Scope.Groups, func(g string) bool { return !slices.Contains(have, g) }) {
			continue
		}
		r.n.Ambiguities = slices.DeleteFunc(r.n.Ambiguities, func(s string) bool { return s == ambOtherGroup })
		fc.out.Stats["amb/"+ambOtherGroup]--
		fc.out.Stats["match/other-group-confirmed"]++
	}
}

// coveredBy reports whether the schedule_changes notices sharing a special
// hours notice's key claim every group it names. The broad key ignores
// groups, so without this "All drop-in skating and ice sports, cancelled"
// collapsed into a skating group copy alone and the ice sports cancellation
// was lost. A closure or a cancellation that names no group is the whole
// facility's and needs a copy in every group: "The facility is closed and
// all programs cancelled." collapsed into the one group it was also posted
// under, and the other groups had no notice at all. Any other notice with no
// groups collapses as before. A group none of whose schedules can run on the
// notice's dates (a holiday group the class also resolved to) needs no copy.
func (fc *facCtx) coveredBy(n *notice, survivors []*rec) bool {
	switch n.Scope.Level {
	case "group", "class", "facility":
	default:
		return true
	}
	have := map[string]bool{}
	for _, s := range survivors {
		gs := s.n.Scope.Groups
		if len(gs) == 0 && s.n.Group != "" {
			gs = []string{s.n.Group}
		}
		if len(gs) == 0 {
			return true // claims the whole facility
		}
		for _, g := range gs {
			have[g] = true
		}
	}
	need := n.Scope.Groups
	if len(need) == 0 && (n.Effects.Closure || n.Effects.Cancelled) {
		// a closure or a cancellation naming no group is the whole
		// facility's ("The facility is closed and all programs cancelled."
		// in the special hours): a copy posted under some of the groups
		// does not say it for the others
		for _, m := range fc.matchers {
			need = append(need, m.label)
		}
	}
	for _, g := range need {
		if !have[g] && fc.groupMayRun(g, n.Dates) {
			return false
		}
	}
	return true
}

// groupMayRun reports whether the group's schedules may run on some date of
// ds. Effective ranges are negative-only evidence: the group is ruled out
// only when every schedule has a known range and none overlaps the dates.
// Undated or weekday-only spans rule nothing out.
func (fc *facCtx) groupMayRun(label string, ds *DateSpan) bool {
	if ds == nil || (len(ds.Dates) == 0 && ds.From.IsZero() && ds.To.IsZero()) {
		return true
	}
	day := func(d schema.Date) int { return int(d) / 10 }
	for _, m := range fc.matchers {
		if m.grp.GetLabel() != label {
			continue
		}
		for sch := range m.grp.Schedules() {
			er, ok := sch.ComputeEffectiveDateRange()
			if !ok {
				return true
			}
			in := func(lo, hi int) bool { // [lo, hi] overlaps er; 0 is open
				return (er.To.IsZero() || lo == 0 || lo <= day(er.To)) &&
					(er.From.IsZero() || hi == 0 || hi >= day(er.From))
			}
			if len(ds.Dates) > 0 {
				for _, d := range ds.Dates {
					if in(day(d), day(d)) {
						return true
					}
				}
			} else if in(day(ds.From), day(ds.To)) {
				return true
			}
		}
		return false
	}
	return true // not a group of this facility; cannot rule it out
}

// dedupeKey builds the comparison key for a notice: dates + effect kinds +
// scope. Broad scopes (group/class/facility) share a key so the city's merged
// facility-level phrasing ("skating and ice sports") matches the per-group
// copies ("skating"); collapse then checks the copies cover its groups
// (coveredBy). Effects are compared by kind, not payload: the two copies of
// one restriction are written differently ("25 m warm pool", "25m warm
// pool").
func dedupeKey(n *notice) string {
	var d string
	if n.Dates != nil {
		d = fmt.Sprint(n.Dates.Dates, "|", n.Dates.From, "|", n.Dates.To, "|", n.Dates.OpenEnded, "|", n.Dates.Weekdays)
	}
	e := n.Effects
	eff := fmt.Sprint(e.Cancelled, e.Added, e.TimeChange, e.Closure, e.SeasonalHours, e.ModifiedHours, e.Restriction != "", e.SeeSchedule != "")
	var sc string
	switch n.Scope.Level {
	case "group", "class", "facility":
		sc = "broad"
	case "activity":
		var t string
		if n.Time != nil {
			t = fmt.Sprintf("%d-%d", n.Time.StartMin, n.Time.EndMin)
		}
		// fold and sort the labels: the two copies may have matched
		// different label spellings of the same activities
		folded := make([]string, len(n.Scope.Activities))
		for i, a := range n.Scope.Activities {
			folded[i] = foldText(a)
		}
		slices.Sort(folded)
		sc = "act:" + strings.Join(slices.Compact(folded), ",") + "@" + t
	case "amenity":
		sc = "amenity:" + foldText(n.Scope.Phrase)
	default:
		// the text the parser read, so a completion's key is its
		// sentence, not the two lines it was posted as
		t := n.RawText
		if n.Reading != "" {
			t = n.Reading
		}
		sc = "none:" + foldText(t)
	}
	return d + "||" + eff + "||" + sc
}

// place converts this facility's recs into flat Objects plus the reference
// hierarchy, descending each notice to the most specific guaranteed level:
// facility, group (including unresolved multiple-candidate matches),
// activity (raw label; novel for activities absent from the published
// schedule), or concrete per-date sessions (with added times referenced
// separately from published ones).
func (fc *facCtx) place() {
	if len(fc.recs) == 0 {
		return
	}

	// raw activity labels per group, for validating placement targets
	actsByGroup := map[string]map[string]bool{}
	for _, m := range fc.matchers {
		set := map[string]bool{}
		for _, e := range m.acts {
			for _, l := range e.labels {
				set[l] = true
			}
		}
		actsByGroup[m.label] = set
	}

	// tree builders, in stable first-reference order
	type actB struct {
		novel    bool
		objects  []string
		sessions map[sessKey]*epb.Session_builder
		sessOrd  []sessKey
	}
	type grpB struct {
		objects []string
		acts    map[string]*actB
		actOrd  []string
	}
	var facObjects []string
	groups := map[string]*grpB{}
	var grpOrd []string
	grp := func(label string) *grpB {
		g := groups[label]
		if g == nil {
			g = &grpB{acts: map[string]*actB{}}
			groups[label] = g
			grpOrd = append(grpOrd, label)
		}
		return g
	}
	act := func(label, name string, novel bool) *actB {
		g := grp(label)
		a := g.acts[name]
		if a == nil {
			a = &actB{sessions: map[sessKey]*epb.Session_builder{}}
			g.acts[name] = a
			g.actOrd = append(g.actOrd, name)
		}
		if novel {
			a.novel = true
		}
		return a
	}

	for i := range fc.recs {
		r := &fc.recs[i]
		fc.out.Objects = append(fc.out.Objects, fc.buildObject(r))

		if r.kind != "notice" {
			// structural/ignored/unparsed fragments live where posted
			if r.n.Group != "" {
				g := grp(r.n.Group)
				g.objects = append(g.objects, r.id)
			} else {
				facObjects = append(facObjects, r.id)
			}
			continue
		}

		sc := r.n.Scope
		switch sc.Level {
		case "activity", "class":
			if sc.MatchQuality == matchMultiple {
				// candidates only; stays at group level
				gls := targetGroups(sc, r.n.Group)
				if len(gls) == 0 {
					facObjects = append(facObjects, r.id)
				}
				for _, gl := range gls {
					g := grp(gl)
					g.objects = append(g.objects, r.id)
				}
				continue
			}
			gls := targetGroups(sc, r.n.Group)
			placedAny := false
			for _, label := range sc.Activities {
				for _, gl := range gls {
					if !actsByGroup[gl][label] && !r.novel {
						continue
					}
					if len(r.sessions) > 0 {
						// a session hangs only on the label whose schedule
						// produced its slot, not on every spelling or group
						// the notice matched
						var mine []sessKey
						for _, sk := range r.sessions {
							if sk.label == "" || sk.group == gl && sk.label == label {
								mine = append(mine, sessKey{date: sk.date, start: sk.start, end: sk.end})
							}
						}
						if len(mine) == 0 {
							continue
						}
						a := act(gl, label, r.novel)
						placedAny = true
						for _, sk := range mine {
							s := a.sessions[sk]
							if s == nil {
								s = &epb.Session_builder{Date: int32(sk.date), Start: int32(sk.start), End: int32(sk.end)}
								a.sessions[sk] = s
								a.sessOrd = append(a.sessOrd, sk)
							}
							if r.n.Effects.Added {
								s.Added = append(s.Added, r.id)
							} else {
								s.Objects = append(s.Objects, r.id)
							}
						}
					} else {
						a := act(gl, label, r.novel)
						placedAny = true
						a.objects = append(a.objects, r.id)
					}
				}
			}
			if !placedAny {
				// no group/activity node to hang it on; keep at group/facility
				if len(gls) > 0 {
					for _, gl := range gls {
						g := grp(gl)
						g.objects = append(g.objects, r.id)
					}
				} else {
					facObjects = append(facObjects, r.id)
				}
			}
		case "group":
			gls := targetGroups(sc, r.n.Group)
			if len(gls) == 0 {
				facObjects = append(facObjects, r.id)
			}
			for _, gl := range gls {
				g := grp(gl)
				g.objects = append(g.objects, r.id)
			}
		default: // facility, amenity, none
			facObjects = append(facObjects, r.id)
		}
	}

	// finalize the tree, matcher (schedule) order first for groups
	var order []string
	for _, m := range fc.matchers {
		if _, ok := groups[m.label]; ok {
			order = append(order, m.label)
		}
	}
	for _, gl := range grpOrd {
		if !slices.Contains(order, gl) {
			order = append(order, gl)
		}
	}
	var pbGroups []*epb.Group
	for _, gl := range order {
		gb := groups[gl]
		var pbActs []*epb.Activity
		for _, name := range gb.actOrd {
			ab := gb.acts[name]
			slices.SortFunc(ab.sessOrd, func(x, y sessKey) int {
				if x.date != y.date {
					return int(x.date - y.date)
				}
				if x.start != y.start {
					return x.start - y.start
				}
				return x.end - y.end
			})
			var sessions []*epb.Session
			for _, sk := range ab.sessOrd {
				sessions = append(sessions, ab.sessions[sk].Build())
			}
			pbActs = append(pbActs, epb.Activity_builder{
				Label:    name,
				Novel:    ab.novel,
				Objects:  ab.objects,
				Sessions: sessions,
			}.Build())
		}
		pbGroups = append(pbGroups, epb.Group_builder{
			Label:      gl,
			Objects:    gb.objects,
			Activities: pbActs,
		}.Build())
	}
	fc.out.Facilities = append(fc.out.Facilities, epb.Facility_builder{
		Name:    fc.fac.GetName(),
		Objects: facObjects,
		Groups:  pbGroups,
	}.Build())
}

// targetGroups picks the group labels a scoped notice applies to.
func targetGroups(sc scope, posted string) []string {
	if len(sc.Groups) > 0 {
		return sc.Groups
	}
	if posted != "" {
		return []string{posted}
	}
	return nil
}

func (fc *facCtx) buildObject(r *rec) *epb.Object {
	b := epb.Object_builder{
		Id:           r.id,
		Kind:         objectKind(r.kind),
		Reason:       r.reason,
		Facility:     fc.fac.GetName(),
		Source:       sourceToProto(r.n.Source),
		SourceGroup:  r.n.Group,
		DuplicateOf:  r.duplicateOf,
		BlockHash:    r.blockHash,
		Seq:          int32(r.seq),
		Section:      r.n.Section,
		DateText:     r.n.DateText,
		RawHtml:      r.n.RawHTML,
		RawText:      r.n.RawText,
		Reading:      r.n.Reading,
		Dates:        dateSpanToProto(r.n.Dates),
		Time:         timeAssocToProto(r.n.Time),
		MatchQuality: matchQualityToProto(r.n.Scope.MatchQuality),
		Phrase:       r.n.Scope.Phrase,
		Amenity:      r.n.Scope.Amenity,
		Ambiguities:  r.n.Ambiguities,
	}
	for _, s := range r.sources {
		b.Sources = append(b.Sources, sourceToProto(s))
	}
	if r.off != [2]int{} {
		b.HtmlStart = proto.Int32(int32(r.off[0]))
		b.HtmlEnd = proto.Int32(int32(r.off[1]))
	}
	if r.kind == "notice" {
		b.ProducedBy = producedByParser
		b.Effects = effectsToProto(r.n.Effects)
		if r.n.Scope.MatchQuality == matchMultiple {
			b.Candidates = r.n.Scope.Activities
		}
	}
	return b.Build()
}

// sourceToProto maps the internal source names to the schema enum.
func sourceToProto(source string) epb.Object_Source {
	switch source {
	case "special_hours":
		return epb.Object_SPECIAL_HOURS
	case "notifications":
		return epb.Object_NOTIFICATIONS
	case "schedule_changes":
		return epb.Object_SCHEDULE_CHANGES
	}
	return epb.Object_SOURCE_UNSPECIFIED
}

// matchQualityToProto maps the internal match quality names to the schema
// enum ("" means no subject matching applied).
func matchQualityToProto(q string) epb.Object_MatchQuality {
	switch q {
	case matchExact:
		return epb.Object_EXACT
	case matchNormalized:
		return epb.Object_NORMALIZED
	case matchFuzzy:
		return epb.Object_FUZZY
	case matchNovel:
		return epb.Object_NOVEL
	case matchMultiple:
		return epb.Object_MULTIPLE
	case matchScopePhrase:
		return epb.Object_SCOPE_PHRASE
	case matchNone:
		return epb.Object_NONE
	}
	return epb.Object_MATCH_QUALITY_UNSPECIFIED
}

// relationToProto maps the internal slot relation names to the schema enum.
func relationToProto(rel string) epb.TimeAssoc_Relation {
	switch rel {
	case relExact:
		return epb.TimeAssoc_EXACT
	case relWithin:
		return epb.TimeAssoc_WITHIN
	case relCovers:
		return epb.TimeAssoc_COVERS
	case relOverlaps:
		return epb.TimeAssoc_OVERLAPS
	case relNovel:
		return epb.TimeAssoc_NOVEL
	case relNone:
		return epb.TimeAssoc_NONE
	case relUnchecked:
		return epb.TimeAssoc_UNCHECKED
	}
	return epb.TimeAssoc_RELATION_UNSPECIFIED
}

func objectKind(kind string) epb.Object_Kind {
	switch kind {
	case "notice":
		return epb.Object_NOTICE
	case "unparsed":
		return epb.Object_UNPARSED
	case "ignored":
		return epb.Object_IGNORED
	}
	return epb.Object_KIND_UNSPECIFIED
}

func dateSpanToProto(d *DateSpan) *epb.DateSpan {
	if d == nil {
		return nil
	}
	b := epb.DateSpan_builder{OpenEnded: d.OpenEnded}
	for _, x := range d.Dates {
		b.Dates = append(b.Dates, int32(x))
	}
	if !d.From.IsZero() {
		b.From = proto.Int32(int32(d.From))
	}
	if !d.To.IsZero() {
		b.To = proto.Int32(int32(d.To))
	}
	for _, wd := range d.Weekdays {
		b.Weekdays = append(b.Weekdays, int32(schema.MakeDate(0, 0, 0, wd)))
	}
	return b.Build()
}

func timeAssocToProto(t *TimeAssoc) *epb.TimeAssoc {
	if t == nil {
		return nil
	}
	b := epb.TimeAssoc_builder{
		Text:      t.Text,
		OpenStart: t.OpenStart,
		OpenEnd:   t.OpenEnd,
		Relation:  relationToProto(t.Relation),
		Slots:     t.Slots,
	}
	if t.Text != "" || t.StartMin != 0 || t.EndMin != 0 {
		b.Start = proto.Int32(int32(t.StartMin))
		b.End = proto.Int32(int32(t.EndMin))
	}
	return b.Build()
}

// effectsToProto converts the internal effect flags to the schema's
// repeated-oneof form (one Effect element per active flag, so consumers on
// older schemas see unknown kinds as elements with an unset oneof).
func effectsToProto(e Effects) []*epb.Effect {
	var out []*epb.Effect
	add := func(b epb.Effect_builder) { out = append(out, b.Build()) }
	if e.Cancelled {
		add(epb.Effect_builder{Cancelled: &epb.Effect_Cancelled{}})
	}
	if e.Added {
		add(epb.Effect_builder{Added: &epb.Effect_Added{}})
	}
	if e.TimeChange {
		add(epb.Effect_builder{TimeChange: &epb.Effect_TimeChange{}})
	}
	if e.Closure {
		add(epb.Effect_builder{Closure: &epb.Effect_Closure{}})
	}
	if e.SeasonalHours {
		add(epb.Effect_builder{SeasonalHours: &epb.Effect_SeasonalHours{}})
	}
	if e.ModifiedHours {
		add(epb.Effect_builder{ModifiedHours: &epb.Effect_ModifiedHours{}})
	}
	if e.Restriction != "" {
		add(epb.Effect_builder{Restriction: epb.Effect_Restriction_builder{Text: e.Restriction}.Build()})
	}
	if e.SeeSchedule != "" {
		add(epb.Effect_builder{SeeSchedule: epb.Effect_SeeSchedule_builder{Name: e.SeeSchedule, Url: e.SeeURL}.Build()})
	}
	return out
}
