package enrich

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ottrec/scraper/schema"
)

// The pattern tables below encode the city's phrasing vocabulary, collected
// from the full dataset history (see notes/data-shape.md). All of them run
// against foldText'd or normText'd text; see processSentence for the order
// they apply in, which is load-bearing.
var (
	// boilerplateRe matches standing notices with no schedule meaning
	// (contact-for-hours blurbs, "pickleball moved to the gym schedule");
	// they become ignored/boilerplate objects.
	boilerplateRe = regexp.MustCompile(`^(please contact .*(opening hours|washroom)|public skating is not available at this location|the park is open year ?round|.*can now be found in the .*schedule.*|gymnasium sports will resume in the fall)`)
	// "See Winter Break schedule." cross-references, and the hours a weight
	// room's notice points to instead ("Please see the Winter Break hours.")
	// (capture: the schedule name)
	seeRe = regexp.MustCompile(`(?i)\bsee\s+(?:the\s+)?(.{0,80}?(?:schedule|hours))s?\b`)
	// whole-facility closure sentences ("The facility is closed and all
	// programs cancelled.", "Facility closing at 2 pm"); also sets the
	// closure context for following items. The closure word comes right
	// after the facility and its verb: in "The facility is open but the
	// sauna is closed" the closed thing is the sauna, which subjectClosedRe
	// reads.
	facilityRe = regexp.MustCompile(`^(?:(?:the )?facility(?: is| are| was| were| will be| will remain| remains?| will)?(?: temporarily| now| also| currently| still)? (?:closed|close|closes|closing|not available|unavailable)\b|closing\b)`)
	// a late opening ("The facility will open at 8 am"), which is a closure
	// until then. Only with a clock in the sentence: "The facility will open
	// on Saturday, October 10" closes nothing on the 10th.
	facilityOpensRe = regexp.MustCompile(`^(?:the )?facility (?:will open|opens|opening)\b`)
	// "All drop-ins cancelled" (whole posted scope)
	allDropinsRe = regexp.MustCompile(`^(?:all|both) (?:drop ?ins?|programs)(?: are)?(?: cancelled)?$`)
	// "All <classes> drop-ins" (capture: the class phrase, e.g. "skating and
	// ice sports"), resolved by resolveClass
	allClassRe = regexp.MustCompile(`^(?:all|both) (?:drop ?in )?(.+?)(?: drop ?ins?| programs| sessions| activities)?$`)
	// "Regular season, <date range>" seasonal operating statements
	seasonRe = regexp.MustCompile(`(?i)^(regular season|(?:pre-? ?)+season|post-? ?season)\b[ ,]*`)
	// an hours label riding with a clock range ("Modified hours, 6 am to 8
	// pm", "Monday, August 3, 8 am to 4 pm, facility hours")
	hoursClauseRe = regexp.MustCompile(`^(?:modified |facility |regular |holiday )?(?:facility )?hours$`)
	// a condition on a session that keeps it running ("moved to 25m warm
	// pool", "reduced capacity", "no instructor"): a Restriction, like the
	// "X only" clauses
	noteClauseRe = regexp.MustCompile(`^(?:(?:moved|relocated)(?: inside| outside)? to .+|reduced capacity|half capacity|no instructor)$`)
	closedSeason = regexp.MustCompile(`^closed for the season`)
	// an exception on a facility closure ("closed to daily visitors, except
	// for programs and special events", "with the exception of special
	// programs"), which marks the closure facility-except-programs
	exceptProgramsRe = regexp.MustCompile(`\b(?:except|exception|but programs)\b`)
	// a reason the city sometimes appends after the effect word ("cancelled
	// due to annual maintenance"), which otherwise hides the keyword from the
	// end-anchored patterns below and loses the effect entirely
	kwReason = `(?:\s+(?:due to|because of|owing to|for|during)\s+[^.,;]+)?`
	// a comma clause that is only an effect keyword ("..., cancelled"), with
	// the "daily" a clock beside it can carry ("Closed 6 am to 4 pm daily due
	// to maintenance")
	keywordRe = regexp.MustCompile(`^(?:and |are |is |will be |all )*(cancelled|canceled|added|closed)(?: daily)?` + kwReason + `[. ]*$`)
	// a time-of-day word in an "all" phrase ("all daytime programs"), which
	// restates the clock range of the sentence when there is one (captures:
	// the phrase without it)
	allTimeOfDayRe = regexp.MustCompile(`^(all|both) (?:daytime|day time|morning|afternoon|evening) (.+)$`)
	// an effect keyword glued to the phrase without a comma ("All drop-in
	// skating and ice sports cancelled")
	trailingKwRe  = regexp.MustCompile(`(?i)[ ,]+(?:and |are |is |will be )*(cancelled|canceled|added|closed)` + kwReason + `[. ]*$`)
	untilNoticeRe = regexp.MustCompile(`(?i)\buntil further notice\b`)
	// a heading that ends with what happened to the items under it ("Holiday
	// skates added"); a closure heading is the closure section's rule
	headingKwRe = regexp.MustCompile(`(?i)\s(added|cancelled|canceled)[.: ]*$`)
	// the end-of-season dog swim the city adds at outdoor pools, which is
	// never a row in any published table
	dogSwimRe = regexp.MustCompile(`(?i)\bdogs?\s+swim`)
	// "X is closed ...", "X closed until further notice", "X will be closed",
	// "X will remain closed", "X is currently unavailable" (capture: the
	// subject, without the verb and the adverb)
	subjectClosedRe = regexp.MustCompile(`^(.+?)(?: is| are| was| were| will be| will remain| remains?)?(?: temporarily| now| also| currently| still)? (?:closed|closes|closing|will close|not available|unavailable)\b`)
	// an effect word before the closure word of "<subject> is closed": the
	// words are a statement of their own, not a subject ("Lane swim is
	// cancelled while the pool is closed")
	subjectEffectRe = regexp.MustCompile(`\b(?:cancelled|canceled|added)\b`)
	// "... and all programs cancelled" riding on a subject closure, which
	// upgrades it to a cancellation (capture: the class it names, if any,
	// "group fitness " in "all group fitness drop ins are cancelled"). The
	// city also writes it without "all" ("The pool is closed and programs
	// are cancelled"), which names no class.
	allProgramsRe = regexp.MustCompile(`\b(?:all (.{0,40}?)|)(?:drop ?ins?|programs)(?: are)? cancelled\b`)
	// "All changerooms closed for maintenance": an amenity closure phrased
	// through the "all X" form (capture: the amenity phrase)
	allAmenityClosedRe = regexp.MustCompile(`^(.+?),? (?:are |is )?closed(?: for .+)?$`)
	// genericFacility are words facility names share: a subject of only
	// these is the facility, and none of them is a distinctive token of a
	// facility's name (subject.go). Each entry has a row in vocabRows
	// (vocab_test.go).
	genericFacility = map[string]bool{"facility": true, "centre": true, "complex": true, "building": true, "hall": true, "community": true, "recreation": true, "park": true, "pool": true, "arena": true, "rink": true, "dome": true}
)

// amenityCore are nouns that identify a facility amenity subject; a phrase is
// an amenity if its leading tokens are qualifiers up to a core noun. Each
// entry of both lists has a row in vocabRows (vocab_test.go).
var amenityCore = map[string]bool{
	"pool": true, "pools": true, "tub": true, "sauna": true, "saunas": true,
	"whirlpool": true, "board": true, "boards": true, "slide": true,
	"wall": true, "elevator": true, "changeroom": true, "changerooms": true,
	"court": true, "courts": true, "gym": true, "gymnasium": true,
	"arena": true, "arenas": true, "rink": true, "hill": true, "room": true,
	"rooms": true, "centre": true, "track": true, "field": true,
	"entrance": true, "studio": true, "ramp": true, "washrooms": true,
}

// amenityQualifier are the words that lead to a core noun in a phrase that
// does not end with one ("lap pool heater broken").
var amenityQualifier = map[string]bool{
	"lap": true, "diving": true, "weight": true, "cardio": true,
	"squash": true, "change": true, "athletics": true,
}

// processItem parses one extracted line/item and emits objects for it.
// r is the walk's reading of the line: its text as posted, which becomes
// RawText, and its leading date and the rest, which the walk parsed.
// readAs, when not empty, is the sentence the walk composed for it, which
// the parser reads instead of the line, parsing its date here, and which
// becomes Reading when it differs from the text.
func (b *blockCtx) processItem(st *walkState, r reading, readAs, itemHTML string, off [2]int, links []anchor, extraAmbig []string) {
	raw := strings.TrimSpace(r.text)
	t, reading := raw, ""
	own, working := r.spec, r.rest
	if s := strings.TrimSpace(readAs); s != "" {
		t, own, working = s, nil, s
		if s != raw {
			reading = s
		}
		if sp, rest, ok := parseLeadingDate(s, b.anchor); ok {
			own, working = &sp, rest
		}
	}
	if t == "" {
		return
	}
	b.out.Stats["item"]++
	folded := foldText(t)
	if boilerplateRe.MatchString(folded) {
		b.out.Stats["boilerplate"]++
		b.add("ignored", "boilerplate", notice{
			Section: st.section, DateText: st.headRaw, RawHTML: itemHTML, RawText: raw, Reading: reading,
		}, off, nil, false)
		return
	}

	if r.garbled != nil {
		// a line led by a date that did not parse ("Tuesday, October 5 to 9
		// Thursday, October 8: Lane Swim cancelled"). The date dates nothing
		// (invariant 6), the context above does not apply in its place, and
		// where the date ends and the statement starts is not known: read on,
		// the sentence parser finds the garbled date's last words, a date by
		// themselves, and takes the rest of them into the subject.
		b.out.Stats["unparsed/date-garbled"]++
		b.add("unparsed", "date-garbled", notice{
			Section: st.section, RawHTML: itemHTML, RawText: raw,
			Ambiguities: slices.Clone(r.garbled),
		}, off, nil, false)
		return
	}

	n := notice{
		Section:     st.section,
		DateText:    st.headRaw,
		RawHTML:     itemHTML,
		RawText:     raw,
		Reading:     reading,
		Ambiguities: slices.Clone(extraAmbig),
	}

	// dates: the item's own leading date wins over the head context
	spec := st.head
	if own != nil {
		spec = own
		n.DateText = own.Raw
	}
	if spec != nil {
		n.Ambiguities = append(n.Ambiguities, spec.Ambig...)
	}
	// "until further notice" holds for the whole item: in "The pool is
	// closed until further notice. All swim and aquafitness drop-ins are
	// cancelled." the cancellation lasts as long as the closure
	untilNotice := untilNoticeRe.MatchString(t)

	// multi-sentence items get one parse per sentence ("The 25 m pool is
	// closed between 7:30 and 10:30 am. Lane swim, 7:30 to 8:30 am,
	// cancelled"), sharing the raw text and date context
	if sents := splitSentences(working); len(sents) > 1 {
		mark := len(b.recs)
		for _, s := range sents {
			nn := n
			nn.Ambiguities = slices.Clone(n.Ambiguities)
			b.processSentence(nn, st, spec, s, untilNotice, off, links)
		}
		// per-sentence unparsed records are redundant: the notices carry the
		// full raw text, and an all-unparsed item needs only one record
		notices, unparsed := 0, 0
		for _, r := range b.recs[mark:] {
			switch r.kind {
			case "notice":
				notices++
			case "unparsed":
				unparsed++
			}
		}
		if unparsed > 0 && (notices > 0 || unparsed > 1) {
			kept := b.recs[:mark]
			first := true
			for _, r := range b.recs[mark:] {
				if r.kind != "unparsed" {
					kept = append(kept, r)
					continue
				}
				b.out.Stats["unparsed/"+r.reason]--
				b.out.Stats["object/unparsed"]--
				b.out.Stats["object/unparsed/"+r.reason]--
				if notices == 0 && first {
					// collapse to a single whole-item record
					first = false
					r.reason = "freeform"
					r.n.RawText = n.RawText
					b.out.Stats["unparsed/freeform"]++
					b.out.Stats["object/unparsed"]++
					b.out.Stats["object/unparsed/freeform"]++
					kept = append(kept, r)
				}
			}
			b.recs = kept
		}
		return
	}
	b.processSentence(n, st, spec, working, untilNotice, off, links)
}

// processSentence parses one sentence of an item and emits objects for it.
//
// The order of checks is load-bearing: see-schedule cross-references, then
// time extraction (so closure sentences keep their times), then the
// sentence-level patterns (facility closures, season statements, "<subject>
// is closed" with facility-name -> activity -> amenity subject resolution),
// then comma-clause decomposition into effect keywords / trailing "only"
// restriction / subject phrase, then the "all X" scope
// phrases, the empty-phrase branch (bare effects, date+clock hours items,
// date-only items), and finally the activity/amenity/freeform subject
// resolution with slot validation and session explosion. untilNotice is set
// when the item says "until further notice" in any of its sentences.
func (b *blockCtx) processSentence(n notice, st *walkState, spec *dateSpec, working string, untilNotice bool, off [2]int, links []anchor) {
	openEnded := untilNotice

	defaultLevel := "facility"
	if b.grp != nil {
		defaultLevel = "group"
	}

	var sessions []sessKey
	emit := func(spec *dateSpec) {
		n.Dates = toDateSpan(spec, openEnded)
		n.Ambiguities = dedupeStrings(n.Ambiguities)
		b.out.Stats["notice"]++
		b.out.Stats["scope/"+n.Scope.Level]++
		countEffects(b.out.Stats, n.Effects)
		for _, a := range n.Ambiguities {
			b.out.Stats["amb/"+a]++
		}
		b.add("notice", "", n, off, sessions, n.Scope.MatchQuality == matchNovel)
	}
	unparsed := func(reason string) {
		b.out.Stats["unparsed/"+reason]++
		b.add("unparsed", reason, n, off, nil, false)
	}

	// "See X schedule" cross-references
	if m := seeRe.FindStringSubmatch(working); m != nil {
		n.Effects.SeeSchedule = normText(m[1])
		for _, l := range links {
			if l.Href != "" {
				n.Effects.SeeURL = l.Href
				break
			}
		}
		n.Scope = scope{Level: defaultLevel, MatchQuality: matchScopePhrase}
		emit(spec)
		return
	}

	// a bare pointer elsewhere ("See Outdoor Pools for more information.",
	// "Details: Outdoor pools") carries nothing of its own
	if supplementaryRe.MatchString(strings.TrimSpace(working)) && len(links) > 0 {
		b.out.Stats["ignored/supplementary"]++
		b.add("ignored", "supplementary", n, off, nil, false)
		return
	}

	// a date written into the sentence ("The pool is closed from Monday,
	// March 23 to Sunday, April 12.") is the sentence's own, like a leading
	// one, and beats the head context
	// A head date context is left alone: "The facility will close at 4:30 pm
	// and return to regular hours Friday, June 12" under "Thursday, June 11"
	// is about the 11th. A leading weekday set merges with it ("Sundays,
	// beginning May 24 - 10 am to 5 pm").
	sent := &sentence{src: working}
	ownLeading := spec != nil && spec != st.head
	if spec == nil || (ownLeading && len(spec.Weekdays) > 0 && len(spec.Dates) == 0 && spec.From.IsZero() && spec.To.IsZero()) {
		if em, sp, ok := findEmbeddedDate(working, b.anchor); ok && len(em.Weekdays) == 0 {
			b.out.Stats["date/embedded"]++
			if spec != nil {
				em.Weekdays = spec.Weekdays
				em.Raw = spec.Raw + ", " + em.Raw
			}
			sp.days = em.wholeDays()
			spec = &em
			n.DateText = em.Raw
			n.Ambiguities = append(n.Ambiguities, em.Ambig...)
			sent.claim(sp)
		}
	}

	// time extraction first, so closure sentences keep their times; the
	// finders run per unclaimed segment, so neither reads across the date,
	// except a single-ended mention around whole days ("closed on Thursday,
	// October 15 until 3 pm")
	clocks := sent.claimClockRanges()
	single, noReading := sent.claimSingleEnded()
	clocks = append(clocks, single...)
	for _, cm := range clocks {
		if cm.EndEarly {
			n.Effects.TimeChange = true
		}
	}
	// a clause of start times ("Lane swim, 3:30 pm, cancelled") names
	// sessions, which only the matched activity's slots can resolve; until
	// then it is an unread time like any other
	starts := sent.claimStartTimes()
	// a clock time left over bounds the notice and was not read ("Lane swim
	// at 3:30 pm cancelled" names one session of the day's four), so the
	// notice is marked and does not take the activity's whole day
	unread := sent.unreadClock() || noReading
	if unread || len(starts) > 0 {
		n.Ambiguities = append(n.Ambiguities, ambTimeUnparsed)
	}

	// the sentence-level patterns read the sentence with only the date
	// blanked; the subject and clause rules read it without its clocks either
	working = sent.masked(spanDate)
	fworking := foldText(working)

	// whole-facility closure sentences
	if facilityRe.MatchString(fworking) || (facilityOpensRe.MatchString(fworking) && (len(clocks) > 0 || len(starts) > 0 || unread)) {
		n.Effects.Closure = true
		n.Effects.Cancelled = strings.Contains(fworking, "cancelled") || strings.Contains(fworking, "canceled")
		n.Scope = scope{Level: "facility", MatchQuality: matchScopePhrase}
		if b.grp != nil {
			n.Scope.Level = "group" // scoped by where the city posted it
			n.Scope.Groups = []string{b.grp.label}
		}
		if exceptProgramsRe.MatchString(fworking) {
			n.Ambiguities = append(n.Ambiguities, ambFacilityExceptPrograms)
		}
		st.closureContext = true
		b.emitTimes(&n, spec, clocks, &sessions, emit)
		return
	}

	// season statements
	if closedSeason.MatchString(fworking) {
		n.Effects.Closure = true
		n.Effects.SeasonalHours = true
		n.Scope = scope{Level: defaultLevel, MatchQuality: matchScopePhrase}
		openEnded = true
		emit(spec)
		return
	}
	if m := seasonRe.FindStringSubmatch(working); m != nil {
		n.Effects.SeasonalHours = true
		n.Scope = scope{Level: "facility", MatchQuality: matchScopePhrase, Phrase: normText(m[1])}
		if own, rest, ok := parseLeadingDate(working[len(m[0]):], b.anchor); ok && restIsTrivial(rest) {
			spec = &own
			n.DateText = own.Raw
			n.Ambiguities = append(n.Ambiguities, own.Ambig...)
		}
		emit(spec)
		return
	}

	// "<subject> is closed ..." sentences: the subject resolves to the
	// facility, a part of it, an activity or an amenity (subject.go; an
	// amenity closure makes no claims about activities: one closed arena of
	// two does not cancel the skating in the other)
	fremainder := foldText(sent.remainder())
	if m := subjectClosedRe.FindStringSubmatch(fremainder); m != nil && !strings.HasPrefix(fremainder, "all ") {
		if subjectEffectRe.MatchString(m[1]) {
			// two statements in one sentence. Read as a closure, the first
			// is its subject: the cancellation is lost, and the subject ends
			// with the closed place, so the notice is an amenity closure and
			// warns as one
			unparsed("freeform")
			return
		}
		n.Effects.Closure = true
		n.Effects.Cancelled = allProgramsRe.MatchString(fremainder)
		subject := strings.TrimPrefix(strings.TrimSpace(m[1]), "the ")
		if serviceDeskPhrase(subject) && closureOnly(n.Effects) {
			b.out.Stats["ignored/service-desk"]++
			b.add("ignored", "service-desk", n, off, nil, false)
			return
		}
		n.Scope.Phrase = subject
		sj := b.resolveClosureSubject(subject, n.Effects.Cancelled, fremainder)
		b.out.Stats["subject/closure/"+sj.Reason]++
		if sj.Typo {
			n.Ambiguities = append(n.Ambiguities, ambActivityTypo)
		}
		switch sj.Kind {
		case subjFacility:
			n.Scope.Level = "facility"
			n.Scope.MatchQuality = matchScopePhrase
			if exceptProgramsRe.MatchString(fworking) {
				// "The museum is closed to daily visitors, except for
				// programs and special events": closed to whom the text
				// says, so the day the site publishes a drop-in this warns
				n.Ambiguities = append(n.Ambiguities, ambFacilityExceptPrograms)
			}
		case subjPostedGroup:
			n.Scope.Level = "group"
			n.Scope.Amenity = subject
			n.Scope.MatchQuality = matchScopePhrase
			n.Scope.Groups = []string{b.grp.label}
		case subjClass:
			n.Scope.Amenity = subject
			acts := b.resolveClass(&n, sj.Class)
			b.emitTimesWithSlots(&n, spec, clocks, acts, &sessions, emit)
			return
		case subjPart:
			if n.Effects.Cancelled {
				// the closed part beside the cancellation; a closure alone
				// is the group's, and with an amenity it would read as a
				// notice about a place
				n.Scope.Amenity = subject
			}
			n.Scope.Level = "group"
			n.Scope.Groups = sj.Groups
			n.Scope.MatchQuality = matchScopePhrase
		case subjPartUnmatched:
			n.Scope.Amenity = subject
			n.Scope.Level = "amenity"
			n.Scope.MatchQuality = matchNone
			n.Ambiguities = append(n.Ambiguities, ambPartUnmatched)
		case subjUnit:
			n.Scope.Level = "amenity"
			n.Scope.Amenity = sj.Amenity
			n.Scope.MatchQuality = matchNone
			n.Ambiguities = append(n.Ambiguities, ambActivityNarrowed)
		case subjActivity:
			n.Scope.Level = "activity"
			n.Scope.Activities = actNames(sj.Acts)
			n.Scope.Groups = sj.Groups
			n.Scope.MatchQuality = sj.Quality
			b.emitTimesWithSlots(&n, spec, clocks, sj.Acts, &sessions, emit)
			return
		case subjAmenity, subjOtherFacility:
			n.Scope.Level = "amenity"
			n.Scope.Amenity = sj.Amenity
			n.Scope.MatchQuality = matchNone
		default:
			n.Scope.Level = "none"
			n.Scope.MatchQuality = matchNone
			n.Ambiguities = append(n.Ambiguities, ambActivityUnmatched)
		}
		b.emitTimes(&n, spec, clocks, &sessions, emit)
		return
	}

	// the typed clauses fold into the effects and the subject phrase
	var phraseParts []string
	for _, c := range sent.clauses() {
		switch c.kind {
		case clauseKeyword:
			setKeyword(&n.Effects, c.kw)
		case clauseTimeChange:
			n.Effects.TimeChange = true
		case clauseHours:
			n.Effects.ModifiedHours = true
		case clauseRestriction:
			n.Effects.Restriction = c.text
		case clauseSubject:
			phraseParts = append(phraseParts, c.text)
		}
	}
	phrase := strings.Trim(strings.Join(phraseParts, ", "), " .")
	// keyword glued to the phrase without a comma
	if m := trailingKwRe.FindStringSubmatch(phrase); m != nil {
		setKeyword(&n.Effects, strings.ToLower(m[1]))
		phrase = strings.Trim(phrase[:len(phrase)-len(m[0])], " .,")
	}
	if openEnded && strings.Contains(fworking, "closed") {
		n.Effects.Closure = true
	}
	n.Scope.Phrase = phrase
	fphrase := foldText(phrase)
	if m := allTimeOfDayRe.FindStringSubmatch(fphrase); m != nil && len(clocks) > 0 {
		// "Closed 6 am to 4 pm daily, all daytime programs cancelled": the
		// clock says which programs; without one the word is a class nothing
		// resolves
		fphrase = m[1] + " " + m[2]
	}

	// "all drop-ins cancelled" / "all X cancelled" scope phrases
	if allDropinsRe.MatchString(fphrase) || (fphrase == "" && n.Effects.Cancelled && strings.HasPrefix(fworking, "all")) {
		n.Effects.Cancelled = true
		n.Scope.Level = defaultLevel
		n.Scope.MatchQuality = matchScopePhrase
		if b.grp != nil {
			n.Scope.Groups = []string{b.grp.label}
		}
		// with the sentence's clock: "All drop-ins cancelled, 9 am to noon"
		// is not the whole day
		b.emitTimes(&n, spec, clocks, &sessions, emit)
		return
	}
	if m := allClassRe.FindStringSubmatch(fphrase); m != nil && (n.Effects.any() || spec != nil) {
		// "All changerooms closed for maintenance": an amenity closure, not
		// an activity class. The closure word may already have been taken off
		// the phrase as a trailing keyword, so a bare amenity with the closure
		// effect set reads the same way.
		amenityPhrase := ""
		switch cm := allAmenityClosedRe.FindStringSubmatch(m[1]); {
		case cm != nil:
			amenityPhrase = cm[1]
		case n.Effects.Closure:
			amenityPhrase = m[1]
		}
		if amenityPhrase != "" && isAmenity(amenityPhrase) {
			n.Effects.Closure = true
			n.Scope.Level = "amenity"
			n.Scope.Amenity = amenityName(amenityPhrase)
			n.Scope.MatchQuality = matchScopePhrase
			b.emitTimes(&n, spec, clocks, &sessions, emit)
			return
		}
		acts := b.resolveClass(&n, m[1])
		b.emitTimesWithSlots(&n, spec, clocks, acts, &sessions, emit)
		return
	}

	// hours/closure items: a date context but no subject phrase
	if fphrase == "" {
		switch {
		case n.Effects.any():
			n.Scope.Level = defaultLevel
			if !n.Effects.Closure && !n.Effects.Cancelled && !n.Effects.ModifiedHours {
				n.Ambiguities = append(n.Ambiguities, ambNoSubject)
			}
		case spec != nil && len(clocks) > 0:
			n.Scope.Level = defaultLevel
			switch {
			case st.closureContext:
				n.Effects.Closure = true
			case b.grp != nil:
				// inside a schedule-changes block a bare time is likely an
				// orphaned activity time change, never ignorable facility
				// hours
				n.Scope.Groups = []string{b.grp.label}
				n.Ambiguities = append(n.Ambiguities, ambPossibleActivityTime)
			case strings.Contains(foldText(st.section), "customer service"):
				b.out.Stats["ignored/service-desk"]++
				b.add("ignored", "service-desk", n, off, nil, false)
				return
			case strings.Contains(foldText(st.section), "hours"):
				n.Effects.ModifiedHours = true
			default:
				// bare "date, clock range" items are facility hours (which we
				// don't need to associate further) unless they could be an
				// orphaned activity time change: a range exactly equal to an
				// activity slot on those dates, or one too short to plausibly
				// be facility hours
				// b.grp is nil here (the case above), so every group counts
				var acts []*actEntry
				for _, m := range b.matchers {
					acts = append(acts, m.acts...)
				}
				// only session-length slots are evidence: all-day slots
				// (weight room, hot tub) mirror the facility hours, so an
				// exact match against them carries no signal
				var slots []slotInfo
				for _, s := range gatherSlots(acts, spec) {
					if s.r.End-s.r.Start < 6*60 {
						slots = append(slots, s)
					}
				}
				var exact, short bool
				for _, cm := range clocks {
					for _, c := range cm.Cands {
						if c.End-c.Start < 4*60 {
							short = true
						}
						if rel, _ := clockRelation(c, slots); rel == relExact {
							exact = true
						}
					}
				}
				switch {
				case exact:
					n.Ambiguities = append(n.Ambiguities, ambPossibleActivityTime)
				case short:
					n.Ambiguities = append(n.Ambiguities, ambHoursContext)
				default:
					n.Effects.ModifiedHours = true
				}
			}
		case spec != nil:
			n.Scope.Level = "facility"
			if st.closureContext || strings.Contains(foldText(st.section), "closure") {
				n.Effects.Closure = true
			} else {
				n.Ambiguities = append(n.Ambiguities, ambDateOnlyItem)
			}
		default:
			unparsed("empty")
			return
		}
		b.emitTimes(&n, spec, clocks, &sessions, emit)
		return
	}

	if serviceDeskPhrase(phrase) && closureOnly(n.Effects) && n.Effects.Closure {
		b.out.Stats["ignored/service-desk"]++
		b.add("ignored", "service-desk", n, off, nil, false)
		return
	}

	// "Family Skate, 1 to 1:50 pm" under the heading "Holiday skates added":
	// the heading says what happened to each item of its section. Only an
	// item with a subject, a date and a clock that states no effect of its
	// own takes it, and it is marked: the word is not in the item's text.
	if st.sectionKw != "" && !n.Effects.any() && spec != nil && len(clocks) > 0 {
		setKeyword(&n.Effects, st.sectionKw)
		n.Ambiguities = append(n.Ambiguities, ambEffectFromHeading)
	}

	// activity subject
	q, acts, groups, typo, other := b.matchActivityAcross(phrase, spec)
	if other {
		// a list naming activities of this group and of its siblings
		// ("Family skating, public skating and figure skating" under
		// skating, figure skating being an ice sport)
		n.Ambiguities = append(n.Ambiguities, ambOtherGroup)
	}
	if q == matchNone && b.grp != nil {
		// wrong-group postings ("Public skating, cancelled" under ice
		// sports): match the facility's other groups, marked
		if q2, acts2, groups2, typo2 := b.matchOtherGroups(phrase); q2 != matchNone {
			q, acts, groups, typo = q2, acts2, groups2, typo2
			n.Ambiguities = append(n.Ambiguities, ambOtherGroup)
		}
	}
	if typo && q != matchNone {
		n.Ambiguities = append(n.Ambiguities, ambActivityTypo)
	}
	if q != matchNone && q != matchMultiple && subjectNamesUnitOfActivity(phrase, acts) {
		// the subject names some but not all of the row's numbered units, so
		// it is a place and not the programme; fall through to the amenity
		// branch below rather than claiming the activity
		q, acts, groups = matchNone, nil, nil
		n.Ambiguities = append(n.Ambiguities, ambActivityNarrowed)
	}
	switch q {
	case matchExact, matchNormalized, matchFuzzy:
		n.Scope.Level = "activity"
		n.Scope.Activities = actNames(acts)
		n.Scope.Groups = groups
		n.Scope.MatchQuality = q
	case matchMultiple:
		n.Scope.Level = "activity"
		n.Scope.Activities = actNames(acts)
		n.Scope.Groups = groups
		n.Scope.MatchQuality = q
		n.Ambiguities = append(n.Ambiguities, ambActivityMultiple)
	default:
		if dogSwimRe.MatchString(fphrase) && spec != nil && len(clocks) > 0 {
			// a dog swim is never in the published schedule: the city runs one
			// at the end of an outdoor pool's season and announces it with a
			// date and a time. Without this it reads as unexplained facility
			// hours ("Dogs swim free, 4:30 to 5:30 pm") or as freeform prose.
			// The effect is deliberately left unset when the city does not
			// write one: inventing "added" here would break the rule that an
			// effect comes only from a trigger word in the text.
			n.Scope.Level = "activity"
			n.Scope.Activities = []string{phrase}
			n.Scope.MatchQuality = matchNovel
			n.Ambiguities = append(n.Ambiguities, ambDogSwim)
		} else if isAmenity(phrase) {
			n.Scope.Level = "amenity"
			n.Scope.Amenity = amenityName(fphrase)
			n.Scope.MatchQuality = matchNone
		} else if n.Effects.Added && spec != nil {
			// an added session for an activity not in the published schedule
			// ("Women's only swim, 8:15 to 9:15 pm, added"): expected for
			// additions, and worth surfacing as the new activity itself,
			// labeled by the raw subject phrase
			n.Scope.Level = "activity"
			n.Scope.Activities = []string{phrase}
			n.Scope.MatchQuality = matchNovel
		} else if n.Effects.any() {
			n.Scope.Level = "none"
			n.Scope.MatchQuality = matchNone
			n.Ambiguities = append(n.Ambiguities, ambActivityUnmatched)
		} else if spec == nil {
			unparsed("freeform")
			return
		} else {
			n.Scope.Level = "none"
			n.Scope.MatchQuality = matchNone
			n.Ambiguities = append(n.Ambiguities, ambFreeformItem)
		}
	}
	if n.Scope.Level == "activity" {
		b.checkDateInSchedules(&n, spec, acts)
		acts = b.maybeDisambiguate(&n, spec, clocks, acts)
		// a skating notice whose clock window reaches past the named row: the
		// city writes the block, not the row (see skateSiblings). Only with a
		// clock, which is what bounds what the widening can reach.
		//
		// Widened through every matcher owning one of the matched activities,
		// not just b.grp, so the facility-level copy of a notice widens the
		// same way its group-scoped twin does and the two still collapse.
		if len(clocks) > 0 {
			var sib []*actEntry
			for _, m := range b.matchers {
				if m.owns(acts) {
					sib = append(sib, m.skateSiblings(acts)...)
				}
			}
			// only widen where a sibling actually falls inside the window.
			// Most skating groups have a sibling and most notices do not
			// reach it, and marking those would put a confidence marker on
			// thousands of objects the widening never touched.
			if wide := append(slices.Clone(acts), sib...); len(sib) > 0 &&
				!slices.Equal(touchedBy(clocks, acts, spec), touchedBy(clocks, wide, spec)) {
				acts = wide
				n.Scope.Activities = actNames(acts)
				n.Ambiguities = append(n.Ambiguities, ambSkateWidened)
			}
		}
		// sessions named by their start times, once the activity is known:
		// each time is the start of exactly one slot on the dates, or the
		// times stay unread. After the widening, which is for a window.
		if len(starts) > 0 && !unread {
			if named, narrowed, ok := sessionsByStart(starts, acts, spec, n.Scope.MatchQuality == matchMultiple); ok {
				if narrowed != nil {
					acts = narrowed
					n.Scope.Activities = actNames(acts)
					n.Scope.MatchQuality = matchFuzzy
					n.Ambiguities = slices.DeleteFunc(n.Ambiguities, func(s string) bool { return s == ambActivityMultiple })
					n.Ambiguities = append(n.Ambiguities, ambTimeDisambiguated)
				}
				clocks = append(clocks, named...)
				n.Ambiguities = slices.DeleteFunc(n.Ambiguities, func(s string) bool { return s == ambTimeUnparsed })
				n.Ambiguities = append(n.Ambiguities, ambTimeStartOnly)
			}
		}
	}
	b.emitTimesWithSlots(&n, spec, clocks, acts, &sessions, emit)
}

// resolveClass applies an "all <classes>" phrase: whole group when a segment
// covers the group (or the group titles it matches for facility-level
// notices), otherwise the activities matching a segment.
func (b *blockCtx) resolveClass(n *notice, classPhrase string) []*actEntry {
	segs := classSegments(classPhrase)
	n.Scope.MatchQuality = matchScopePhrase
	if len(segs) == 0 {
		// only stopwords ("all drop-in activities"): everything
		if b.grp != nil {
			n.Scope.Level = "group"
			n.Scope.Groups = []string{b.grp.label}
			return b.grp.acts
		}
		n.Scope.Level = "facility"
		return nil
	}
	if b.grp != nil {
		for _, seg := range segs {
			if b.grp.coversGroup(seg) {
				n.Scope.Level = "group"
				n.Scope.Groups = []string{b.grp.label}
				return b.grp.acts
			}
		}
		var acts []*actEntry
		for _, seg := range segs {
			acts = append(acts, b.grp.matchClass(seg)...)
		}
		if len(acts) > 0 {
			n.Scope.Level = "class"
			n.Scope.Activities = actNames(acts)
			n.Scope.Groups = []string{b.grp.label}
			return acts
		}
		// the city sometimes posts a change under the wrong group ("All
		// drop-in skating" in the swim group): match sibling groups, marked
		var groups []string
		for _, m := range b.matchers {
			if m == b.grp {
				continue
			}
			for _, seg := range segs {
				if m.coversGroup(seg) || subset(seg, m.titleToks) {
					groups = append(groups, m.label)
					acts = append(acts, m.acts...)
					break
				}
				if es := m.matchClass(seg); len(es) > 0 {
					groups = append(groups, m.label)
					acts = append(acts, es...)
				}
			}
		}
		if len(groups) > 0 {
			n.Scope.Level = "class"
			n.Scope.Groups = dedupeStrings(groups)
			n.Scope.Activities = actNames(acts)
			n.Ambiguities = append(n.Ambiguities, ambOtherGroup)
			return acts
		}
		// the segment names part of this group's own title ("all drop-in
		// sports" on a gymnasium sports group). coversGroup wants the title
		// inside the segment; this is the other direction, and it is the same
		// partial match the facility-level path already makes.
		for _, seg := range segs {
			if subset(seg, b.grp.titleToks) {
				n.Scope.Level = "group"
				n.Scope.Groups = []string{b.grp.label}
				n.Ambiguities = append(n.Ambiguities, ambClassTitlePartial)
				return b.grp.acts
			}
		}
		// last resort: the hard-coded ice-class vocabulary, for a facility
		// that names a class no group of its titles and no activity of its
		// own spells ("all ice sports" where the arena files hockey and
		// ringette under skating)
		acts, groups = nil, nil
		for _, m := range b.matchers {
			for _, seg := range segs {
				if es := m.matchClassVocab(seg); len(es) > 0 {
					groups = append(groups, m.label)
					acts = append(acts, es...)
				}
			}
		}
		if len(acts) > 0 {
			n.Scope.Level = "class"
			n.Scope.Groups = dedupeStrings(groups)
			n.Scope.Activities = actNames(acts)
			n.Ambiguities = append(n.Ambiguities, ambClassVocabulary)
			return acts
		}
		n.Scope.Level = "class"
		n.Ambiguities = append(n.Ambiguities, ambClassUnmatched)
		return nil
	}
	// actGroups are the groups of activities matched by class, which placement
	// needs to find their nodes; without them a matched class fell back to the
	// facility node and read there as a whole-facility scope phrase
	var groups, actGroups []string
	var acts []*actEntry
	for _, seg := range segs {
		matched := false
		for _, m := range b.matchers {
			if m.coversGroup(seg) {
				groups = append(groups, m.label)
				matched = true
			}
		}
		if !matched {
			for _, m := range b.matchers {
				if es := m.matchClass(seg); len(es) > 0 {
					actGroups = append(actGroups, m.label)
					acts = append(acts, es...)
				}
			}
		}
	}
	if len(groups) == 0 && len(acts) == 0 {
		// partial title match ("all gymnasium programming" vs the
		// "Gymnasium Sports" group), only once nothing better matched
		for _, seg := range segs {
			for _, m := range b.matchers {
				if subset(seg, m.titleToks) {
					groups = append(groups, m.label)
					acts = append(acts, m.acts...)
				}
			}
		}
		if len(groups) > 0 {
			n.Ambiguities = append(n.Ambiguities, ambClassTitlePartial)
		}
	}
	switch {
	case len(groups) > 0 && len(acts) == 0:
		n.Scope.Level = "group"
		n.Scope.Groups = dedupeStrings(groups)
		for _, m := range b.matchers {
			if slices.Contains(n.Scope.Groups, m.label) {
				acts = append(acts, m.acts...)
			}
		}
	case len(groups) > 0 || len(acts) > 0:
		n.Scope.Level = "class"
		n.Scope.Groups = dedupeStrings(append(groups, actGroups...))
		n.Scope.Activities = actNames(acts)
	default:
		for _, m := range b.matchers {
			for _, seg := range segs {
				if es := m.matchClassVocab(seg); len(es) > 0 {
					groups = append(groups, m.label)
					acts = append(acts, es...)
				}
			}
		}
		n.Scope.Level = "class"
		if len(acts) > 0 {
			n.Scope.Groups = dedupeStrings(groups)
			n.Scope.Activities = actNames(acts)
			n.Ambiguities = append(n.Ambiguities, ambClassVocabulary)
			break
		}
		// a class the facility does not run claims nothing: placed on the
		// facility node as a scope phrase it would read as the whole facility
		n.Scope.MatchQuality = matchNone
		n.Ambiguities = append(n.Ambiguities, ambClassUnmatched)
	}
	return acts
}

// partGenericTokens are words a closed part's name carries that no group
// title does ("squash and racquetball courts", "weight and cardio room").
// Each entry has a row in vocabRows (vocab_test.go).
var partGenericTokens = map[string]bool{"court": true, "courts": true, "room": true, "rooms": true}

// groupsForPart returns the groups whose title names every other word of a
// closed part of the facility, reading pool as swim since no group title says
// pool. A part naming anything no title does ("the therapeutic pool", "the
// arena") matches nothing. Failing that, a list of parts ("the pool and
// gymnasium") claims the groups of the parts that match: a part with no group
// has no drop-ins to cancel.
func groupsForPart(matchers []*groupMatcher, part string) []string {
	if gls := groupsForOnePart(matchers, part); len(gls) > 0 {
		return gls
	}
	var gls []string
	for p := range strings.SplitSeq(strings.ReplaceAll(part, " and ", ","), ",") {
		if strings.TrimSpace(p) != part {
			gls = append(gls, groupsForOnePart(matchers, p)...)
		}
	}
	return dedupeStrings(gls)
}

// namesPartOfFacility reports whether a subject subjectIsFacility accepts on a
// generic word ("the pool") names only some of the facility's groups: the
// whole of Deborah Anne Kirwan Pool, but one part of Richcraft.
func namesPartOfFacility(matchers []*groupMatcher, subject string) bool {
	gls := groupsForPart(matchers, subject)
	return len(gls) > 0 && len(gls) < len(matchers)
}

func groupsForOnePart(matchers []*groupMatcher, part string) []string {
	toks := map[string]bool{}
	for _, t := range tokens(part) {
		switch {
		case partGenericTokens[t]:
		case t == "pool" || t == "pools":
			toks["swim"] = true
		default:
			toks[t] = true
		}
	}
	if len(toks) == 0 {
		return nil
	}
	var gls []string
	for _, m := range matchers {
		if subset(toks, m.titleToks) {
			gls = append(gls, m.label)
		}
	}
	return gls
}

// matchActivity matches a subject phrase against the block's group (or all
// groups for facility-level sources).
func (b *blockCtx) matchActivity(phrase string) (string, []*actEntry, []string, bool) {
	q, acts, groups, typo := b.matchActivityWhole(phrase)
	if pq, pacts, pgroups, ptypo, _, ok := b.matchActivityParts(phrase, q, acts, false); ok {
		b.out.Stats["match/phrase-split"]++
		return pq, pacts, pgroups, ptypo
	}
	return q, acts, groups, typo
}

// matchActivityAcross is matchActivity for a clause subject, where a list may
// name activities of more than one group (see matchActivityParts). other
// reports that a part resolved in a group other than the one the notice was
// posted under.
//
// A list is read across groups only when each activity it resolves to may run
// on the notice's dates. While Sandy Hill Arena's summer ice sports schedule
// was still posted beside the fall one, "figure skating" was its row to the
// letter and the fall "Figure skating (6+)" only a fuzzy match, so the part
// resolved to a row with no session in December: the notice would sit on the
// skating sessions alone, and the ice sports group, where the session it
// cancels is, would have no notice for the day. Such a list is matched as
// matchActivity matches it.
func (b *blockCtx) matchActivityAcross(phrase string, spec *dateSpec) (q string, acts []*actEntry, groups []string, typo, other bool) {
	q, acts, groups, typo = b.matchActivityWhole(phrase)
	pq, pacts, pgroups, ptypo, pother, ok := b.matchActivityParts(phrase, q, acts, true)
	if ok && len(pgroups) > 1 && spec != nil {
		for _, e := range pacts {
			if outsideSchedules([]*actEntry{e}, spec.days()) {
				b.out.Stats["match/phrase-split/across-groups-refused"]++
				q, acts, groups, typo = b.matchActivity(phrase)
				return q, acts, groups, typo, false
			}
		}
	}
	if ok {
		b.out.Stats["match/phrase-split"]++
		if len(pgroups) > 1 {
			b.out.Stats["match/phrase-split/across-groups"]++
		}
		return pq, pacts, pgroups, ptypo, pother
	}
	return q, acts, groups, typo, false
}

// subjectParts splits a subject phrase naming several activities into its
// parts, on the same boundaries classSegments uses.
func subjectParts(phrase string) []string {
	var out []string
	for _, part := range strings.Split(phrase, ",") {
		for _, p := range strings.Split(part, " and ") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// matchActivityParts handles a subject naming more than one activity, which
// matching the whole phrase reads as at most one.
//
// Bernard Grandmaître's "Figure skating and hockey 35+, cancelled" is the case:
// the phrase's tokens are a superset of "Hockey 35+"'s and so match it alone
// and confidently, while "Figure Skating (6+)" is excluded by its age
// qualifier. One of the two named activities was silently left running.
//
// It is deliberately hard to trigger. Every part must resolve to exactly one
// activity on its own, and the parts together must name more activities than
// the whole phrase did, so a single activity whose own label contains "and"
// ("Weight and cardio room", "Stick and Puck - Preschool and Child") keeps the
// whole-phrase match: its parts either fail to resolve or resolve back to the
// same activity. Nothing is picked from among candidates, so this does not
// weaken the never-guess invariant.
//
// With across, a list may span groups. Sandy Hill Arena's "Family skating,
// public skating and figure skating, cancelled" is posted under skating and
// under ice sports, and neither group has all three, so the split failed in
// both and the whole phrase fell back to two candidates. Under a group, a part
// with no match in it may resolve to exactly one activity among the sibling
// groups (other is then set), provided some part is the posted group's; for
// the whole facility, when no single group splits the phrase, each part may
// resolve to exactly one activity across all of them. A part still never picks
// among candidates.
func (b *blockCtx) matchActivityParts(phrase, wholeQ string, whole []*actEntry, across bool) (q string, acts []*actEntry, groups []string, typo, other, ok bool) {
	// if the phrase as written IS an activity, it is not a list. Plenty of
	// activity names carry "and" ("Cardio and strength", "Weight and cardio
	// room", "Stick and Puck", "Step and strength"), and splitting those
	// cancels a neighbouring row the notice never named. An exact or equal-
	// token-set match on the whole phrase settles that it names one thing.
	if wholeQ == matchExact || wholeQ == matchNormalized {
		return "", nil, nil, false, false, false
	}
	parts := subjectParts(phrase)
	if len(parts) < 2 {
		return "", nil, nil, false, false, false
	}
	// byPart matches each part with match, which returns the groups a part
	// resolved in, and takes the split only when every part resolves to
	// exactly one activity.
	byPart := func(match func(p string) (string, []*actEntry, []string, bool)) bool {
		q, acts, groups, typo = matchExact, nil, nil, false
		for _, p := range parts {
			pq, pacts, pgroups, ptypo := match(p)
			if len(pacts) != 1 {
				return false // ambiguous or unmatched: no split
			}
			if !slices.Contains(acts, pacts[0]) {
				acts = append(acts, pacts[0])
			}
			groups = append(groups, pgroups...)
			if matchRank(pq) > matchRank(q) {
				q = pq
			}
			typo = typo || ptypo
		}
		groups = dedupeStrings(groups)
		// worth taking only when it says something the whole phrase did
		// not: either it names more activities, or the whole phrase was
		// ambiguous and the parts resolve it. Every part resolved uniquely
		// to get here, so an ambiguous whole ("Lane swim" against three
		// lane swim rows) is never overridden unless the phrase genuinely
		// has parts.
		return len(acts) > len(whole) || wholeQ == matchMultiple
	}
	none := func() (string, []*actEntry, []string, bool, bool, bool) {
		return "", nil, nil, false, false, false
	}
	if b.grp == nil {
		// a facility-level copy of a notice matches across every group, so a
		// part naming an activity two groups both publish ("figure skating",
		// in skating and in ice sports) is ambiguous here and unambiguous in
		// the group-scoped twin. Splitting within each group in turn keeps the
		// two copies agreeing, which is what lets collapse still pair them.
		type split struct {
			q      string
			acts   []*actEntry
			groups []string
			typo   bool
		}
		var got []split
		saved := b.grp
		for _, m := range b.matchers {
			b.grp = m
			// the group's own whole-phrase match, not the facility's: a
			// phrase that is only a fuzzy match across the facility can name
			// a group's activity exactly, and then it is not a list
			mq, mwhole, _, _ := b.matchActivityWhole(phrase)
			q, a, _, ty, _, ok := b.matchActivityParts(phrase, mq, mwhole, false)
			if ok {
				got = append(got, split{q, a, []string{m.label}, ty})
			}
		}
		b.grp = saved
		switch {
		case len(got) == 1:
			return got[0].q, got[0].acts, got[0].groups, got[0].typo, false, true
		case len(got) == 0 && across:
			// no group has every part: each part on its own, across all of
			// the groups
			if byPart(b.matchActivityWhole) {
				return q, acts, groups, typo, false, true
			}
		}
		return none() // none, or no way to choose
	}
	own := false // a part is the posted group's
	if !byPart(func(p string) (string, []*actEntry, []string, bool) {
		pq, pacts, _, ptypo := b.matchActivityWhole(p)
		if pq != matchNone || !across {
			own = own || len(pacts) == 1
			return pq, pacts, []string{b.grp.label}, ptypo
		}
		// not an activity of this group: the sibling groups, where it
		// must still be exactly one
		saved := b.grp
		b.grp = nil
		defer func() { b.grp = saved }()
		pq, pacts, pgroups, ptypo := b.matchActivityWhole(p)
		other = other || len(pacts) == 1
		return pq, pacts, pgroups, ptypo
	}) {
		return none()
	}
	if other && !own {
		// every part is a sibling's: a wrong-group posting, which
		// matchOtherGroups reads
		return none()
	}
	if !other {
		// all of the posted group's own, which placement takes from the
		// notice rather than from the scope
		groups = nil
	}
	return q, acts, groups, typo, other, true
}

// matchRank orders match qualities weakest-last, so a split phrase reports the
// weakest of its parts.
func matchRank(q string) int {
	switch q {
	case matchExact:
		return 0
	case matchNormalized:
		return 1
	case matchFuzzy:
		return 2
	}
	return 3
}

func (b *blockCtx) matchActivityWhole(phrase string) (string, []*actEntry, []string, bool) {
	if b.grp != nil {
		r := b.grp.match(phrase)
		return r.Quality, r.Acts, nil, r.Typo
	}
	order := []string{matchExact, matchNormalized, matchFuzzy, matchMultiple}
	byQ := map[string][]*actEntry{}
	byQGroups := map[string][]string{}
	byQTypo := map[string]bool{}
	for _, m := range b.matchers {
		r := m.match(phrase)
		if r.Quality == matchNone {
			continue
		}
		byQ[r.Quality] = append(byQ[r.Quality], r.Acts...)
		byQGroups[r.Quality] = append(byQGroups[r.Quality], m.label)
		byQTypo[r.Quality] = byQTypo[r.Quality] || r.Typo
	}
	for _, q := range order {
		if len(byQ[q]) == 0 {
			continue
		}
		acts, groups := byQ[q], dedupeStrings(byQGroups[q])
		typo := byQTypo[q]
		if q == matchFuzzy && len(acts) > 1 {
			q = matchMultiple
		}
		return q, acts, groups, typo
	}
	return matchNone, nil, nil, false
}

// matchOtherGroups matches a phrase against the facility's groups other
// than the block's own, for wrong-group postings.
func (b *blockCtx) matchOtherGroups(phrase string) (string, []*actEntry, []string, bool) {
	saved := b.grp
	b.grp = nil
	defer func() { b.grp = saved }()
	q, acts, groups, typo := b.matchActivity(phrase)
	groups = slices.DeleteFunc(groups, func(g string) bool { return g == saved.label })
	if len(groups) == 0 {
		return matchNone, nil, nil, false
	}
	return q, acts, groups, typo
}

// serviceDeskPhrase reports whether a phrase unambiguously refers to the
// customer service desk, closures of which don't affect any schedule and
// are ignored ("Customer Service is closed.", "Client Services Desk").
func serviceDeskPhrase(s string) bool {
	toks := tokens(s)
	if len(toks) == 0 {
		return false
	}
	core := false
	for _, t := range toks {
		switch t {
		case "service", "services", "desk", "desks":
			core = true
		case "customer", "customers", "client", "clients":
		default:
			return false
		}
	}
	return core
}

// closureOnly reports whether the effects carry nothing beyond a closure
// (and possibly modified hours).
func closureOnly(e Effects) bool {
	e.Closure = false
	e.ModifiedHours = false
	e.SeasonalHours = false
	return !e.any()
}

// isAmenity reports whether the phrase names a facility amenity: qualifier
// tokens leading to a core amenity noun.
func isAmenity(phrase string) bool {
	toks := tokens(phrase)
	if len(toks) > 0 && amenityCore[toks[len(toks)-1]] {
		return true
	}
	for i, t := range toks {
		if amenityCore[t] {
			return true
		}
		if !amenityQualifier[t] || i >= 3 {
			return false
		}
	}
	return false
}

// numberToks returns a phrase's numeric tokens. The city enumerates physical
// units with them ("courts 1, 2, 3, 5, 7 and 9").
func numberToks(s string) map[string]bool {
	m := map[string]bool{}
	for _, t := range tokens(s) {
		if t != "" && t[0] >= '0' && t[0] <= '9' {
			m[t] = true
		}
	}
	return m
}

// subjectNamesUnitOfActivity reports whether a closure subject names some but
// not all of the numbered units its matched activity covers: Bob MacQuarrie's
// "Squash court 3 is closed until further notice." against the row
// "Squash courts 1, 2, 3, 5, 7 and 9". The drop-in keeps running on the other
// five courts, so the notice is an amenity closure and must not claim the
// activity (invariant 5).
//
// The match that gets here is the edit-distance one, which pairs court with
// courts and ignores the numbers either side of them. Numbers are meaning,
// not spelling: without this the whole row closes, for as long as the city
// leaves an open-ended notice up.
//
// Both halves of the test are load-bearing. The subject must name a physical
// unit, so an age range ("hockey 18+") is never read as a unit count. Its
// numbers must be a non-empty proper subset of every matched activity's, so a
// subject naming no units, or the same ones the row does, still scopes to the
// activity: Nepean Sportsplex publishes "Squash court 3" as a row of its own
// beside "Squash - courts 1, 2, and 4", and closing that one really does close
// the drop-in.
func subjectNamesUnitOfActivity(subject string, acts []*actEntry) bool {
	if len(acts) == 0 || !isAmenity(subject) {
		return false
	}
	sub := numberToks(subject)
	if len(sub) == 0 {
		return false
	}
	for _, a := range acts {
		for t := range sub {
			if !a.toks[t] {
				return false
			}
		}
		covers := false
		for t := range a.toks {
			if t != "" && t[0] >= '0' && t[0] <= '9' && !sub[t] {
				covers = true
				break
			}
		}
		if !covers {
			return false
		}
	}
	return true
}

// amenityName trims an amenity phrase to its leading noun phrase (through
// the first core noun), unless the whole phrase ends with a core noun
// ("roger senecal arena").
func amenityName(phrase string) string {
	toks := tokens(phrase)
	if len(toks) > 0 && amenityCore[toks[len(toks)-1]] {
		return strings.Join(toks, " ")
	}
	for i, t := range toks {
		if amenityCore[t] {
			return strings.Join(toks[:i+1], " ")
		}
	}
	return strings.Join(toks, " ")
}

func setKeyword(e *Effects, kw string) {
	switch kw {
	case "cancelled", "canceled":
		e.Cancelled = true
	case "added":
		e.Added = true
	case "closed":
		e.Closure = true
	}
}

func countEffects(stats map[string]int, e Effects) {
	for k, v := range map[string]bool{
		"cancelled": e.Cancelled, "added": e.Added, "timeChange": e.TimeChange,
		"closure": e.Closure, "seasonalHours": e.SeasonalHours,
		"modifiedHours": e.ModifiedHours,
		"restriction":   e.Restriction != "", "seeSchedule": e.SeeSchedule != "",
	} {
		if v {
			stats["effect/"+k]++
		}
	}
}

// toDateSpan converts the item's date spec. openEnded is the sentence's
// "until further notice" (or "closed for the season"): under a single date
// with no range, that date is when it starts ("Saturday, January 24" over
// "The pool is closed for maintenance until further notice."), not the one
// day it applies.
func toDateSpan(spec *dateSpec, openEnded bool) *DateSpan {
	if spec == nil || spec.empty() {
		if openEnded {
			return &DateSpan{OpenEnded: true}
		}
		return nil
	}
	ds := &DateSpan{OpenEnded: spec.OpenEnded || openEnded}
	if openEnded && len(spec.Dates) == 1 && spec.From.IsZero() && spec.To.IsZero() {
		ds.From = schema.MakeDateFromGo(spec.Dates[0])
		ds.Weekdays = append(ds.Weekdays, spec.Weekdays...)
		return ds
	}
	for _, d := range spec.Dates {
		ds.Dates = append(ds.Dates, schema.MakeDateFromGo(d))
	}
	if !spec.From.IsZero() {
		ds.From = schema.MakeDateFromGo(spec.From)
	}
	if !spec.To.IsZero() {
		ds.To = schema.MakeDateFromGo(spec.To)
	}
	ds.Weekdays = append(ds.Weekdays, spec.Weekdays...)
	return ds
}

func dedupeStrings(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// slotInfo is one concrete schedule slot an item might refer to, with the
// schedule it comes from: its effective range, and the group and raw
// activity label a session on it belongs to.
type slotInfo struct {
	label string
	r     schema.ClockRange
	wd    time.Weekday
	hasWd bool
	fixed schema.Date // non-zero for fixed-date (holiday) slots
	er    schema.DateRange
	erOK  bool
	group string
	act   string
}

// gatherSlots collects the matched activities' slots that could fall on the
// spec's dates (or weekdays; all slots when no dates resolved).
func gatherSlots(acts []*actEntry, spec *dateSpec) []slotInfo {
	dates := []time.Time(nil)
	wds := map[time.Weekday]bool{}
	all := true
	if spec != nil {
		dates = spec.days()
		for _, d := range dates {
			wds[d.Weekday()] = true
		}
		if len(dates) == 0 {
			for _, wd := range spec.Weekdays {
				wds[wd] = true
			}
		}
		all = len(wds) == 0
	}
	var slots []slotInfo
	for _, e := range acts {
		for _, ref := range e.refs {
			sched := ref.Schedule()
			er, erOK := sched.ComputeEffectiveDateRange()
			group, act := ref.ScheduleGroup().GetLabel(), ref.GetLabel()
			for tm := range ref.Times() {
				r, ok := tm.GetRange()
				if !ok {
					continue
				}
				if sd, ok := tm.SingleDate(); ok {
					if all || slices.ContainsFunc(dates, func(d time.Time) bool {
						return schema.MakeDateFromGo(d)/10 == sd/10
					}) {
						slots = append(slots, slotInfo{label: fmt.Sprintf("%s %s", sd, r), r: r, fixed: sd, group: group, act: act})
					}
					continue
				}
				wd, ok := tm.GetWeekday()
				if !ok {
					continue
				}
				if !all {
					if !wds[wd] {
						continue
					}
					if len(dates) > 0 && erOK && !slices.ContainsFunc(dates, func(d time.Time) bool {
						return d.Weekday() == wd && !dateOutsideRange(er, d)
					}) {
						continue
					}
				}
				slots = append(slots, slotInfo{label: fmt.Sprintf("%s %s", wd, r), r: r, wd: wd, hasWd: true, er: er, erOK: erOK, group: group, act: act})
			}
		}
	}
	return slots
}

// dateOutsideRange reports whether d is excluded by the schedule's effective
// range (negative-only semantics: a range can only rule a date out).
func dateOutsideRange(er schema.DateRange, d time.Time) bool {
	x := schema.MakeDateFromGo(d) / 10
	if !er.From.IsZero() && x < er.From/10 {
		return true
	}
	if !er.To.IsZero() && x > er.To/10 {
		return true
	}
	return false
}

const (
	relExact     = "exact"
	relWithin    = "within"
	relCovers    = "covers"
	relOverlaps  = "overlaps"
	relNovel     = "novel"
	relNone      = "none"
	relUnchecked = "unchecked"
)

func relRank(rel string) int {
	switch rel {
	case relExact:
		return 4
	case relWithin:
		return 3
	case relCovers:
		return 2
	case relOverlaps:
		return 1
	}
	return 0
}

// clockRelation computes how a clock range relates to the slots, and which
// slots it touches.
func clockRelation(c schema.ClockRange, slots []slotInfo) (string, []slotInfo) {
	rel := relNone
	var touched []slotInfo
	for _, s := range slots {
		var r string
		switch {
		case s.r == c:
			r = relExact
		case s.r.Start <= c.Start && c.End <= s.r.End:
			r = relWithin
		case c.Start <= s.r.Start && s.r.End <= c.End:
			r = relCovers
		case c.Start < s.r.End && s.r.Start < c.End:
			r = relOverlaps
		default:
			continue
		}
		touched = append(touched, s)
		if relRank(r) > relRank(rel) {
			rel = r
		}
	}
	return rel, touched
}

func slotLabels(slots []slotInfo) []string {
	var out []string
	for _, s := range slots {
		out = append(out, s.label)
	}
	return dedupeStrings(out)
}

// explode enumerates the concrete sessions the spec's dates select from the
// slots (nil when the dates can't be enumerated). A weekday slot is taken
// only on dates its own schedule's effective range allows, so a slot kept
// for one date of a range is not exploded onto the others.
func explode(spec *dateSpec, slots []slotInfo) []sessKey {
	if spec == nil {
		return nil
	}
	var out []sessKey
	for _, d := range spec.days() {
		dd := schema.MakeDateFromGo(d) / 10
		for _, s := range slots {
			switch {
			case s.fixed != 0 && s.fixed/10 == dd:
			case s.hasWd && s.wd == d.Weekday() && !(s.erOK && dateOutsideRange(s.er, d)):
			default:
				continue
			}
			out = append(out, sessKey{date: schema.MakeDateFromGo(d), start: int(s.r.Start), end: int(s.r.End), group: s.group, label: s.act})
		}
	}
	return dedupeSess(out)
}

// explodeClock enumerates sessions for an explicit clock range on the spec's
// dates (added times).
func explodeClock(spec *dateSpec, r schema.ClockRange) []sessKey {
	if spec == nil {
		return nil
	}
	var out []sessKey
	for _, d := range spec.days() {
		out = append(out, sessKey{date: schema.MakeDateFromGo(d), start: int(r.Start), end: int(r.End)})
	}
	return dedupeSess(out)
}

func dedupeSess(s []sessKey) []sessKey {
	slices.SortFunc(s, func(a, b sessKey) int {
		return cmp.Or(cmp.Compare(a.date, b.date), cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end),
			cmp.Compare(a.group, b.group), cmp.Compare(a.label, b.label))
	})
	return slices.Compact(s)
}

// checkDateInSchedules marks activity-scoped notices whose resolved dates
// fall outside every schedule range the matched activities appear in.
func (b *blockCtx) checkDateInSchedules(n *notice, spec *dateSpec, acts []*actEntry) {
	if spec == nil {
		return
	}
	if outsideSchedules(acts, spec.days()) {
		n.Ambiguities = append(n.Ambiguities, ambDateOutsideSched)
	}
}

// outsideSchedules reports whether every schedule listing one of acts has a
// known effective range and none of them covers any of dates. Ranges are
// negative-only evidence, so a schedule with no range rules nothing out.
func outsideSchedules(acts []*actEntry, dates []time.Time) bool {
	if len(dates) == 0 {
		return false
	}
	sawRange := false
	for _, e := range acts {
		for _, ref := range e.refs {
			er, ok := ref.Schedule().ComputeEffectiveDateRange()
			if !ok {
				return false // an unbounded schedule; can't exclude anything
			}
			sawRange = true
			for _, d := range dates {
				if !dateOutsideRange(er, d) {
					return false
				}
			}
		}
	}
	return sawRange
}

// maybeDisambiguate narrows a multiple-candidate activity match when exactly
// one candidate has an exact slot for the item's time on the item's dates.
func (b *blockCtx) maybeDisambiguate(n *notice, spec *dateSpec, clocks []clockMention, acts []*actEntry) []*actEntry {
	if n.Scope.MatchQuality != matchMultiple || len(clocks) != 1 || n.Effects.Added {
		return acts
	}
	var hit []*actEntry
	for _, e := range acts {
		slots := gatherSlots([]*actEntry{e}, spec)
		for _, c := range clocks[0].Cands {
			if rel, _ := clockRelation(c, slots); rel == relExact {
				hit = append(hit, e)
				break
			}
		}
	}
	if len(hit) == 1 {
		n.Scope.Activities = actNames(hit)
		n.Scope.MatchQuality = matchFuzzy
		n.Ambiguities = slices.DeleteFunc(n.Ambiguities, func(s string) bool { return s == ambActivityMultiple })
		n.Ambiguities = append(n.Ambiguities, ambTimeDisambiguated)
		return hit
	}
	return acts
}

// sessionsByStart resolves start times to the sessions they name: for each
// time, the one clock range among the activities' slots on the notice's
// dates that starts at one of its readings, as a mention of that range.
// ok is false, and nothing is resolved, when the dates cannot be enumerated
// or a time is the start of no slot or of slots with different ends. With
// multiple, acts are the candidates of an ambiguous match, and the times
// resolve only when they do for exactly one of them, which is returned as
// narrowed (the same deterministic exception as maybeDisambiguate).
func sessionsByStart(starts []startMention, acts []*actEntry, spec *dateSpec, multiple bool) (named []clockMention, narrowed []*actEntry, ok bool) {
	if len(acts) == 0 || spec == nil || len(spec.days()) == 0 {
		return nil, nil, false
	}
	if multiple {
		var hit *actEntry
		for _, e := range acts {
			if cms, _, ok := sessionsByStart(starts, []*actEntry{e}, spec, false); ok {
				if hit != nil {
					return nil, nil, false
				}
				hit, named = e, cms
			}
		}
		if hit == nil {
			return nil, nil, false
		}
		return named, []*actEntry{hit}, true
	}
	slots := gatherSlots(acts, spec)
	for _, sm := range starts {
		var found []schema.ClockRange
		for _, s := range slots {
			if slices.Contains(sm.Cands, int(s.r.Start)) && !slices.Contains(found, s.r) {
				found = append(found, s.r)
			}
		}
		if len(found) != 1 {
			return nil, nil, false
		}
		named = append(named, clockMention{Text: sm.Text, Cands: found, Inferred: sm.Inferred, StartOnly: true})
	}
	return named, nil, true
}

// emitTimes emits the notice once per clock mention (or once with none),
// without slot validation (no activity scope).
func (b *blockCtx) emitTimes(n *notice, spec *dateSpec, clocks []clockMention, sessOut *[]sessKey, emit func(*dateSpec)) {
	b.emitTimesWithSlots(n, spec, clocks, nil, sessOut, emit)
}

// touchedBy returns the labels of every slot of acts that any clock candidate
// relates to, sorted and deduplicated, which is what emitTimesWithSlots would
// end up reporting.
func touchedBy(clocks []clockMention, acts []*actEntry, spec *dateSpec) []string {
	if len(acts) == 0 {
		return nil
	}
	slots := gatherSlots(acts, spec)
	var out []string
	for _, cm := range clocks {
		for _, c := range cm.Cands {
			if _, touched := clockRelation(c, slots); len(touched) > 0 {
				out = append(out, slotLabels(touched)...)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// emitTimesWithSlots emits the notice once per clock mention, attaching the
// best-relating candidate interpretation, its slot relation, and the
// concrete sessions the notice descends to; emit takes the spec the notice
// is dated by. A range with a clock on an end is emitted in pieces (see
// dateSpec.pieces): each end day with its own clock, the days between with
// the sentence's clocks.
func (b *blockCtx) emitTimesWithSlots(n *notice, spec *dateSpec, clocks []clockMention, acts []*actEntry, sessOut *[]sessKey, emit func(*dateSpec)) {
	if spec != nil {
		if pieces := spec.pieces(); pieces != nil {
			for _, p := range pieces {
				pc := p.clocks
				if pc == nil {
					pc = clocks
				}
				b.emitTimesWithSlots(n, &p.spec, pc, acts, sessOut, emit)
			}
			return
		}
	}
	if len(clocks) == 0 {
		*sessOut = nil
		if len(acts) > 0 && (n.Effects.Cancelled || n.Effects.Closure) && !slices.Contains(n.Ambiguities, ambTimeUnparsed) {
			// whole-activity cancellation: all its slots on those dates. Not
			// when the notice gave a time that was not read: it names some
			// of them
			if slots := gatherSlots(acts, spec); len(slots) > 0 {
				n.Time = &TimeAssoc{Relation: relCovers, Slots: slotLabels(slots)}
				*sessOut = explode(spec, slots)
			}
		}
		emit(spec)
		return
	}
	var slots []slotInfo
	if len(acts) > 0 {
		slots = gatherSlots(acts, spec)
	}
	base := *n
	for _, cm := range clocks {
		nn := base
		nn.Ambiguities = slices.Clone(base.Ambiguities)
		best := cm.Cands[0]
		rel, touched := relUnchecked, []slotInfo(nil)
		// tie: another reading relates to the slots as well as the best one,
		// so the slots do not decide between them
		tie := false
		if len(acts) > 0 {
			rel, touched = clockRelation(best, slots)
			for _, c := range cm.Cands[1:] {
				switch r, t := clockRelation(c, slots); {
				case relRank(r) > relRank(rel):
					best, rel, touched, tie = c, r, t, false
				case r == rel && rel != relNone:
					tie = true
				}
			}
			switch {
			case cm.StartOnly:
				// the named session, not what its range overlaps
				touched = slices.DeleteFunc(touched, func(s slotInfo) bool { return s.r != best })
			case (rel == relExact || rel == relCovers) && (nn.Effects.Cancelled || nn.Effects.Closure):
				// the relation is the best over the slots, and the consumer
				// reads exact and covers on a cancellation as "the whole
				// slot": a slot the time only overlaps is not cancelled by it
				// ("Pickleball, 6:30 to 7:30 am, cancelled" beside a 7 to 8 am
				// slot of the same row), so it is not on the notice
				touched = slices.DeleteFunc(touched, func(s slotInfo) bool {
					return s.r.Start < best.Start || s.r.End > best.End
				})
			}
		}
		if cm.Inferred {
			// inferred when it is the only reading, or the one the slots
			// confirm: "8:30 - 10:00" beside an 8:30 to 10 am slot and an
			// 8:30 to 10 pm one is either (invariant 2)
			if len(cm.Cands) == 1 || (rel != relNone && len(acts) > 0 && !tie) {
				nn.Ambiguities = append(nn.Ambiguities, ambMeridiemInferred)
			} else {
				nn.Ambiguities = append(nn.Ambiguities, ambMeridiemAmbiguous)
			}
		}
		if len(acts) > 0 {
			switch {
			case nn.Effects.Added && rel == relExact:
				nn.Ambiguities = append(nn.Ambiguities, ambAddedScheduled)
			case nn.Effects.Added && rel == relNone:
				rel = relNovel
			case rel == relNone && (nn.Effects.Cancelled || nn.Effects.Closure):
				nn.Ambiguities = append(nn.Ambiguities, ambNoSlotOverlap)
			}
		}
		nn.Time = &TimeAssoc{
			Text:      cm.Text,
			StartMin:  int(best.Start),
			EndMin:    int(best.End),
			OpenStart: cm.OpenStart,
			OpenEnd:   cm.OpenEnd,
			Relation:  rel,
			Slots:     slotLabels(touched),
		}
		switch {
		case nn.Effects.Added:
			// the added time itself is the session
			*sessOut = explodeClock(spec, best)
		case len(touched) > 0:
			*sessOut = explode(spec, touched)
		default:
			*sessOut = nil
		}
		if len(acts) > 0 {
			b.out.Stats["time/relation/"+rel]++
		}
		nn.Ambiguities = dedupeStrings(nn.Ambiguities)
		save := *n
		*n = nn
		emit(spec)
		*n = save
	}
}
