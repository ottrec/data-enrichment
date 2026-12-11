# Hacking on the enrichment parser

Continuation notes for `enrich/` + `cmd/enrich`. Read
[implementation.md](implementation.md) first for the pipeline overview and
corpus numbers; this file is the code map, the invariants, and the workflow.

## Code map

- `schema/enrichment.proto` — the public output schema (flat objects +
  Facility > Group > Activity > Session id-reference tree; see
  implementation.md "Output shape"). Regenerate with `go generate ./schema`
  (buf + go tool protoc-gen-go, opaque API, same setup as the scraper).
- `record.go` — the internal intermediate representation (`notice`/`scope`,
  internal DateSpan/TimeAssoc/Effects) the item parser produces before
  placement converts it to protobuf. Effects booleans are only ever set from
  literal trigger words; scope.Activities carries raw activity labels (the
  canonical dataset join key). `notice.RawText` is the source text as
  posted and `notice.Reading` the sentence the parser read when the walk
  composed one (a completion), else empty.
- `text.go` — `normText` (display text; keeps `\n` from `<br>`, strips
  zero-width/nbsp), `foldText` (lowercase, punctuation folded; kills colons,
  so clock/date parsing must run on normText and only keyword/token work on
  folded), `tokens`/`tokenSet` (stemmed + stopworded). The `stemMap`
  (skating→skate, aqua→aquafit, ...) and `stopTokens` (drop/ins/all/
  programming/...) feed activity matching, class segments, and
  `subjectIsFacility` alike; edit with care. An entry needs a row in
  `vocabRows` (vocab_test.go): the phrase that needs it and what the phrase
  resolves to (matching.md "The word lists"). `skatings` is in the stemMap
  because Tom Brown Arena writes it (see matching.md).
- `html.go` — `splitBlock` → `blockPart` (heading/para/list) and nested
  `liNode`s. `nodeText` concatenates text nodes with no separator (the city
  splits bold mid-word: `<strong>T</strong>hursday`), `<br>` → `\n`. A
  liNode's Head excludes nested lists; Links collected per node (see-schedule
  URLs). `listItems` takes a list under an `<li>` at any depth as its
  nested list, and a list written directly in a list as the nested list of
  the `<li>` before it; a list that was not the `<li>`'s own child was in
  neither the head nor the items.
- `sentence.go` — `sentence{src, spans}`: one sentence of an item and the
  byte spans its finders claimed over it (the embedded date with the clocks
  on its ends, the clock ranges, the single-ended mentions). The text is
  never rewritten; a finder runs over each unclaimed segment on its own
  (`segments()`), so a pattern with `\s+` in it cannot match across a
  claimed span, and `claim` only records the span and keeps the list
  sorted (an empty span is dropped; nothing can overlap). The one reading
  across a span is a single-ended mention around a date span of whole
  days (`span.days`, clock.go). `masked()` is
  the source with the claimed spans blanked to spaces, offsets kept, which
  the sentence-level patterns read. `remainder()` is the masked text with its blanks closed up
  (`clauseText`: runs of spaces become one, a space before a period or a
  comma goes): a span takes nothing but itself, so a comma is a clause
  boundary wherever the city wrote it ("Public swim, 1 to 3 pm, 25m pool
  only" reads "Public swim,, 25m pool only"), and nothing dangles because a
  date span and a clock span hold the preposition that introduced them
  ("From 11 am to 2 pm, all drop-in programs are cancelled" reads ", all
  drop-in programs are cancelled"); a single-ended mention leaves its
  keyword. `clauses()` splits the remainder at its commas and types each
  segment: keyword (`keywordRe`, with its reason), time change ("schedule
  change"), hours label (`hoursClauseRe`), restriction ("X only", a
  `noteClauseRe` note, or a bare "only" left beside a clock span, each only
  with a subject before it), conjunction ("and"/"or" or punctuation alone),
  else subject. The bare "only" is typed because read as a subject it
  matches "Women's only swim" and the notice claims a second activity.
  `rewrite_contract_test.go` guards the finders: the spans take exactly the
  clauses they cover, the remainder's words are the sentence's minus the
  spans', no "from"/"between" is left behind.
- `date.go` — `parseLeadingDate(s, anchor) (dateSpec, rest, ok)`. dateSpec
  carries exactly one form: enumerated Dates, From/To range, Weekdays set,
  or OpenEnded; `restIsTrivial` decides "the text was only a date"
  (tolerates a trailing parenthetical). Garbled text (date-like leftovers
  right after a parse, e.g. "July 6 to 10 Friday, July 10") returns ok=false
  with `date-garbled` in Ambig — callers keep the raw head and mark items:
  a head with lines under it dates nothing and marks them, a line with more
  than the date on it is one `unparsed/date-garbled` object (`processItem`:
  where the date ends and the statement starts is not known), and
  `findEmbeddedDate` returns a garbled date written into a sentence as a
  spec with no dates and no span, so the notice is undated and marked.
  Year resolution: `resolveDate` (single; written weekday must agree, a
  weekday-matched candidate >300d out loses to a near one, marked; one
  kept more than 183 days out is marked `date-year-unconfirmed`) and
  `resolveRange` (joint: each candidate year places both endpoints, scored
  by weekday agreements, ties to anchor proximity with a range containing
  the anchor at distance zero, as ottrecidx's effective ranges read it, so
  one typo'd endpoint can't drag the range a year off; a weekday-validated
  range more than 183 days out is marked too). Words are punctuation-trimmed and
  empties skipped ("Wednesday , November 26"); `commaAfter` looks at the
  source token, so comma-enumerated days ("October 1, 2, 3, 4, 16, and 26")
  extend the list while `clockAhead`/`clockAfterAnd` stop it at an hour
  ("October 12, 7 am to 4 pm", "October 12, 7 and 8 pm"); a comma before
  the clock word keeps the day ("January 3 and 4, noon to 4 pm"). "Until
  <date>" heads set only To (From zero; enrichidx `applies` and `dated`
  handle To-only spans). `parseWeekdaySet` takes "-" as well as "to" for a
  range, backing off a dangling dash ("Saturday and Sunday - 10 am to 5
  pm") so the set still parses. A word ends at a comma with or without a
  space after it (`dateWordRe`): "December 23,1:30 to 8:15 pm" is the day
  and a clock. A hedge after the joiner (`dateHedges`: "December 14 until
  approximately February 1") is a range taken as written and marked
  `date-end-approximate`. A weekday, or a month with a day that did not
  parse, left after a joiner the range did not take ("Monday, December 21
  to Wednesday, December 23rd") is `date-garbled` like any date-like
  leftover: the date read so far is one end of a range, not a day of its
  own. A month alone after the joiner is not ("May 1 until September
  2026" is `findEmbeddedDate`'s month-only end). A spec holds dates or a
  range, so a date written as both is garbled too: a day after a range
  ("October 6 to 8 and 10") and a range after days ("October 6 and 8 to
  10"), unless a clock word ends it ("October 6 and 8 to 10 pm" is a day
  and hours). `findEmbeddedDate` finds a date written
  into a sentence ("The pool is closed from Monday, March 23 to Sunday,
  April 12.", "closed between November 3, 2025 and February 1, 2026",
  "closed until December 1", "starting May 1 until September 2026", which
  takes the month's last day with `date-month-only`, as does a bare "until
  October", read as the first such month ending on or after the anchor, and
  marked `date-year-unconfirmed` when that is more than 210 days off): a
  start with no end found ("from August 22 to spring 2028") is open and
  marked `date-end-unstated` unless the sentence says until further notice.
  Only expressions led
  by a weekday/month name, optionally introduced by a from/until/between
  word (which decides the side of the span), never one after a reopening
  cue (reopen/return/resume), and "July 3 - 10 am" is a date and a clock.
  It returns the span of the expression with its preposition; `remainder()`
  takes it out. A clock written on an end of a range ("between Thursday,
  May 21 at 5 pm and Friday, May 22 at 5:30 pm", "until Monday, September
  21 at 4 pm"; `edgeClock`: "at <clock>" that does not start a clock
  range) is in the span and on the spec as `StartClock` and `EndClock`,
  and `pieces()` reads such a spec as the notices it makes: the start day
  from its clock (open-end), the days between whole, the end day until its
  clock (open-start); a one-sided range keeps its open side; a same-day
  range is not split and its clocks stay out of the reading. A start clock
  is taken only when a second date follows it ("from May 21 at 5 pm" alone
  is a From with the clock outside the span).
- `clock.go` — `findClockRanges(s) []clockMention`, each with its `Span`,
  over one segment, and the per-segment drivers on the sentence:
  `claimClockRanges` (the ranges of every unclaimed segment, claimed) and
  `claimSingleEnded` (the `singleEndedPats` table tried pattern by pattern
  over the unclaimed segments, the first match claimed, then again on what
  is left, so a mention is found once and no pattern reads across a span; a
  mention with no plausible reading, a bare 12, midnight or a 24-hour
  time, is claimed, yields nothing and is reported unread, which
  `processSentence` marks `time-unparsed`; `edgeClock` does the same for
  such a clock on an end of a date range, through the spec's markers).
  `bridgedSingleEnded` is the exception: after a pattern's segments, the
  pattern reads the segment before and the segment after a date span of
  whole days as one text, starting in the first and taking its clock from
  the second ("The pool will be closed on Thursday, October 15 until 3
  pm" is closed until 3 pm on the 15th; "will close on Friday, June 12 at
  4 pm"). Whole days are enumerated dates and nothing else
  (`dateSpec.wholeDays`): around a range, an open end or a date with a
  clock of its own nothing is read. `unreadClock` reports a clock time
  (minutes, a meridiem, noon or midnight) left in an unclaimed segment
  after the finders, which `processSentence` marks `time-unparsed`.
  `singleEndedMention` builds the mention for a clock on one side of the
  day, and the date grammar uses it for the clocks on a range's ends.
  A match needs a meridiem/noon/midnight/colon on at least one
  side ("December 13 and 14" is not a clock). Missing meridiems produce
  candidates: >12h readings dropped when a shorter exists, sorted
  shortest-first, `Inferred` set. A range's span takes the "from" or
  "between" that introduced it, so the preposition goes with its object;
  the mention's text is the range alone. "and" joins a range only after
  "between" ("between 7:30 and 10:30 am"; "Lane swim at 7 and 8 pm" is two
  times, not a range). `claimStartTimes` takes a comma clause after the
  subject that is nothing but clock times ("Lane swim, 3:30 pm,
  cancelled", "Roller skating, 6:15 and 7:20 pm, cancelled"; "8:30 and
  9:30 am" is two starts) as `startMention`s, each with its readings in
  minutes, both meridiems when it has none; at least one time of the
  clause is a clock by itself. A start time written any other way ("at 7
  and 8 pm") is left for `unreadClock`. `clocksAndKeywords` is the walk's
  test for a line that is nothing but clock ranges, prepositions included
  ("from 8 to 9 am"), with or without effect keywords ("8:30 to 10 am,
  added"): a line with no subject of its own.
- `match.go` — `groupMatcher` (one per schedule group; actEntry per
  normalized activity name with folded spellings + token sets from label and
  name). `match`: exact folded string → equal token sets → subset either
  direction; 2+ candidates always come back as `multiple`, never picked.
  `matchActivity` (item.go) wraps `matchActivityWhole` with
  `matchActivityParts`, which splits a subject naming several activities
  (`subjectParts`); matching.md has the three rules that keep it off a single
  activity whose label contains "and". `matchActivityAcross` is the clause
  subject's entry: there a list may span groups, each part resolving in the
  posted group or else to one activity among its siblings
  (`matched-other-group`, which `confirmCopies` in enrich.go drops before
  `collapse` when each sibling carries its own copy; matching.md "A list
  spanning groups").
  `coversGroup` (group title tokens ⊆ class segment tokens) and
  `matchClass` (segment tokens ⊆ activity tokens) drive "all X" phrases;
  `classSegments` splits on commas and " and ". `iceClassVocab` +
  `matchClassVocab` are the last-resort hard-coded taxonomy for "all skating"
  and "all ice sports" (see matching.md); they run only after everything else
  has failed and always mark `class-matched-by-vocabulary`. `skateSiblings` +
  `owns` widen a matched skate activity to its group's other skate activities,
  for a notice whose clock window reaches past the row it names; `owns` is what
  makes the facility-level copy widen the same way its group-scoped twin does,
  so the two still collapse.
- `subject.go` — `resolveClosureSubject(subject, cancelled, fremainder)`,
  the subject of a "<subject> is closed" sentence resolved to a kind and
  the reason that decided it, counted as `subject/closure/<reason>` in the
  stats (not in the output). The subject is what `subjectClosedRe` leaves
  after "the": the verb and the adverb come off in the regex ("will
  remain", "remains", "is currently", "still"), so the last word of the
  subject is the subject's. The kinds: facility (`facility-generic`: only
  generic words, "the facility", "the pool" at a pool; `facility-name-token`:
  a distinctive word of the facility's name; `facility-list-with-desk`: a
  list of the facility and its service desk, "the complex and client
  services", `facilityWithDesk`), posted-group
  (`cancelled-under-group`: a cancelling closure posted under a group),
  class (`class-named`: the class the cancellation names, "all group fitness
  drop-ins"), part (`part-groups`: a part whose groups `groupsForPart`
  finds, "squash and racquetball courts" cancelling, "the pool" at a complex
  closed or cancelling; a closure alone is the groups' and carries no
  amenity), part-unmatched (`part-unmatched`, the marker
  `closed-part-unmatched`), unit (`unit-of-row`: some of the numbered units
  a row runs on, `subjectNamesUnitOfActivity`), activity (`activity-exact`,
  `-normalized`, `-fuzzy`; not a fuzzy match on a place named for the
  activity, `placeNamedForActivity`: "Elizabeth Manley Figure Skating
  Arena" is an amenity, not Figure skating), other-facility (`other-facility`: every
  distinctive token of another facility's name, at least two of them,
  `namesOtherFacility` over the version's names; "Meridian Theatres @
  Centrepointe" at Ben Franklin Place is an amenity named after that
  facility), amenity (`amenity-core`, `isAmenity`), none (`unmatched`, the
  marker `activity-unmatched`). The closure form's order is facility, the
  cancelling cases, unit, activity, other facility, amenity, and it is not
  the clause form's (the fold in `processSentence`: activity with the other
  groups, unit, dog swim, amenity, novel, none). The two differ on purpose:
  a closure names a place, so the facility and its parts come before the
  activities and a match with several candidates falls through to amenity
  ("The steam room is closed" beside a "Hot tub and steam room" row would
  otherwise be a multiple-candidate warning); a clause names an activity
  ("Public swim, 1 to 3 pm, cancelled"), so it never considers the facility
  (Splash Wave Pool's "wave pool" would close it) and keeps a multiple match
  as candidates. d.md of the structural review measured both unifications
  and rejected them.
- `item.go` — `processItem` is the heart; **the order of checks is load-
  bearing**: boilerplate → item's own leading date (beats head context) →
  see-schedule ("See Winter Break schedule.", and "Please see the Winter
  Break hours.") → facilityRe (whole-facility sentences; sets
  st.closureContext; also "closing at X". The closure word comes right
  after "the facility" and its verb, so "The facility is open but the
  sauna is closed" goes on to `subjectClosedRe`. `facilityOpensRe` is the
  late opening "will open at X", which `claimSingleEnded` reads as closed
  until X, and counts only with a clock in the sentence: "The facility
  will open on Saturday, October 10" is no closure) → "closed for the
  season" → "Regular/Pre/Post season, <range>". Before all of that, a bare
  cross-reference with a link ("See Outdoor Pools for more information.",
  "Details: Outdoor pools") is ignored/supplementary; "See X schedule" is
  still a SeeSchedule notice. Then the embedded date: a headless sentence
  (or one led by a weekday set, which merges) takes it as its own date; a
  head date context is never overridden ("...and return to regular hours
  Friday, June 12" under "Thursday, June 11" is about the 11th)
  → `claimClockRanges` and `claimSingleEnded` over the unclaimed segments,
  then `time-unparsed` when a clock time is left in one ("Lane swim, 3:30
  pm, cancelled"),
  after which the sentence-level patterns read the sentence with the date
  blanked and the subject and clause rules read `remainder()` → subjectClosedRe ("X is closed", skipped for "all "
  prefixes, and unparsed when the words before the closure hold an effect
  word of their own, `subjectEffectRe`: "Lane swim is cancelled while the
  pool is closed" is two statements; the subject resolved by `resolveClosureSubject` in the closure
  order, subject.go, and the kind mapped to a scope) →
  the typed clause fold: `sentence.clauses()` types each comma segment
  (see sentence.go) and the loop folds them, a keyword into its effect, a
  ("closed daily due to maintenance" is one: `keywordRe` takes the "daily"
  a clock beside it carries), a
  time change into TimeChange, an hours label ("Modified hours", "facility
  hours") into ModifiedHours, a restriction ("25m pool only", "moved to 25m
  warm pool", "reduced capacity", "no instructor", or a bare "only" after
  a clock, with the text as written) into Restriction, a subject into the
  phrase parts; conjunctions are dropped → trailing keyword glued
  without comma → allDropinsRe (emitted with the sentence's clocks; a
  time-of-day word in the phrase, "all daytime programs", is dropped when
  the sentence has a clock, `allTimeOfDayRe`, and is an unresolved class
  when it has none) → allClassRe → empty-phrase branch (bare
  effects, date+clock hours items, date-only items) → activity match →
  amenity → freeform. Bare date+clock items: closureContext ⇒ Closure; in a
  schedule_changes block always `possible-activity-time` (never dismissed as
  facility hours); in special_hours/notifications ⇒ ModifiedHours unless the
  range exactly equals an activity slot on those dates or is <4h.
  "Until further notice" is read once per item and holds for every
  sentence of it; `toDateSpan` turns it (and "closed for the season") under
  a single date into a From with an open end.
  Also here: `resolveClass` (empty segments = "all drop-in activities" ⇒
  whole scope; both of its `class-unmatched` exits try `matchClassVocab`
  first), `gatherSlots` (fixed-date times via `SingleDate` ymd
  equality; weekday times filtered by the spec's weekdays and by schedule
  effective ranges as negative-only evidence; each `slotInfo` carries its
  schedule's range, group and raw label), `explode` (sessions on
  `dateSpec.days()`: the dates, or the range up to 366 days kept to its
  weekdays; a weekday slot only on dates its own schedule's range allows),
  `clockRelation` (exact > within > covers >
  overlaps), `maybeDisambiguate` (a `multiple` match narrowed only when
  exactly one candidate has an exact slot), `emitTimesWithSlots` (one
  notice per clock mention; picks the best-relating meridiem candidate,
  `meridiem-inferred` when no other reading relates as well and
  `meridiem-ambiguous` when one does; on
  a cancellation or closure whose relation is exact or covers, only the
  slots inside the time are on the notice, since the consumer reads those
  two relations as the whole slot;
  `emit` takes the spec the notice is dated by, and a range with a clock on
  an end is emitted in its `pieces()`, each end day with its own clock and
  the days between with the sentence's clocks; with no clock a cancellation
  or closure takes every slot of the activity on the dates, except under
  `time-unparsed`, where the notice gave a time that was not read),
  `sessionsByStart` (start times resolved once the activity is matched:
  each time is the start of exactly one clock range among the activity's
  slots on the notice's dates, which becomes a `StartOnly` mention of that
  range, exact, placed on that slot alone and marked `time-start-only`;
  one time naming no slot, or slots with different ends, and all of them
  stay `time-unparsed`; with a multiple match the times resolve only when
  they do for exactly one candidate, as in `maybeDisambiguate`; it runs
  after the skate widening, which is for a window).
  The word lists here (`genericFacility`, `amenityCore`,
  `amenityQualifier`, `partGenericTokens`) follow text.go's rule: an entry
  needs a row in `vocabRows`.
- `enrich.go` — version loop, per-fragment `rec` collection (`blockCtx.add`
  assigns block seq + id and every heading/date-context/boilerplate fragment
  becomes an ignored object), walkState lifetimes (head reset by headings;
  closureContext reset by headings and after each list; `sectionKw`, the
  effect keyword a heading ends with, `headingKwRe`, set and reset by
  headings), the list walk as
  flatten then resolve (the completion rule, next section),
  `collapse` (special_hours
  notices matching a schedule_changes notice on dates, effect kinds and
  scope become ignored/duplicate stubs, provided the matching copies claim
  every group the notice names that may run on its dates (`coveredBy`,
  `groupMayRun`: effective ranges only rule a group out), and every group
  of the facility when it is a closure or a cancellation naming none;
  survivors get Sources. The
  broad scope bucket ignores groups so the facility's merged phrasing
  matches the per-group copies; effects compare by kind so "25 m" and "25m"
  restrictions match; a notice with no scope keys on its text, the reading
  when it has one), and `place`
  (converts recs to Objects and builds the reference tree; sessions filled
  from rec.sessions, each only under the group and label whose slot
  produced it (added times, which no slot produced, under every matched
  label), `added` vs `objects` split by Effects.Added).
- `cmd/enrich` — `-versions n` (0=all), `-o` stdout/dir/stats-only,
  `-format json|pb|golden`; stats to stderr, aggregated over versions.
  `internal/dataver` is the shared version-cache iterator (same as the dump
  tools); `EachPB` yields the raw protobuf, which `cmd/mkcorpus` uses.
- `internal/golden` — `Render` (the golden rendering: objects by block, only
  the fields that are set, one `at:` line per placement, sessions per
  activity; ids, seq, offsets, raw HTML and block hashes left out) and
  `Diff` (the changed region with the block and object headers above it).
  A `reading:` line under the header shows what the parser read when it
  differs from the raw text.
  Shared by the golden test, the corpus properties and `-format golden`.
  `Fixtures` and `Load` read and enrich the corpus for both test binaries.
  `Consumer` renders enrichidx's answers for one fixture: its published
  sessions enumerated through ottrecidx over a window of a week before to
  six weeks after the anchor (weekday times inside their schedule's
  effective range, fixed-date times on their date), with per-day facility
  and group `Warning` runs, per-session `Session` and facility and group
  `ScopeCancelled` / `ScopeCancelledStated`, and `Added`; only non-empty
  answers are written. It records the answers, not /today's use of them.
- `enrich/golden_test.go` + `enrich/properties_test.go` — `TestGolden` (one
  parallel subtest per fixture, `-run 'Golden/minto-.*'` works) and
  `TestCorpusProperties` (the summary golden); `cmd/mkcorpus` writes the
  fixtures, oldest version per distinct facility snapshot, trimmed of
  description, address, coordinates, errors and links, with the version's
  other facilities beside it by name alone (a subject can name one of
  them); `-blocks-only` drops the schedule structure from the key. See
  Workflow.
- `enrich/vocab_test.go`: `vocabRows`, one row per entry of the seven word
  lists: the fixture and phrase the entry decides and `want`, what the
  phrase resolves to (the closure reason, the scope, the match quality),
  or, for an entry no fixture needs, the reading it exists for and a probe.
  `TestVocabularyMotivation` requires `want` with the entry and a change
  without it; `TestVocabularyCovered` fails on an entry with no row.
- `enrichidx/golden_test.go` — `TestConsumerGolden`, the consumer golden:
  `golden.Consumer` per fixture against `enrichidx/testdata/consumer`, a
  file only for fixtures with an answer (2,577 of 2,801). The one golden a
  trust-rule change in enrichidx shows up in.
- `enrichidx/` — the consumer API and trust rules: `Join` indexes an output
  by facility, group and session; `Session`, `ScopeCancelled` /
  `ScopeCancelledStated`, `Added`, `Warning` and `Items` are what the website
  asks. `markerPolicy` rates every marker stated, likely or warn and
  `objectTrust` takes the weakest of an object's rows (see Marker
  vocabulary); `monthOnlyEnd` is the one date-conditional marker rule beside
  the table.
- `report/` + `cmd/report` — the HTML debugging report (source blocks with
  highlighted extraction ranges beside their objects, hover-paired). The
  fastest way to eyeball parser behavior on a version.

### The list walk

A list is read in two steps. `flatten` turns the `<li>` tree into units in
document order, one per line (a `<br>` line is a unit of its own), each
with its `reading` from the walk-level parsers (`parseLeadingDate`,
`clocksAndKeywords`): a date alone, a date with a rest that is a bare clock or a
statement, a garbled date, a bare clock, or a statement; a clock with an
effect keyword and no subject ("8:30 to 10 am, added") is a clock, so under
a statement it completes it ("PD Day Public Swim - training and whale pools
only" over "Friday, November 20, 8:30 to 10 am, added" reads "PD Day Public
Swim - training and whale pools only, 8:30 to 10 am, added"), and with no
statement above it is the `no-subject` item it was. `processItem`
takes the reading (the paragraph path reads its lines the same way), so a
line's date is parsed once; a completion's composed sentence is parsed
there instead, since it is not the line the walk read. A unit's kind
follows from its reading and whether it has lines under it: a date with
lines under it is a context (the children inherit the date, the line
itself is an ignored `date-context`), a date carrying more than the date
("Sunday, August 23, 5 to 6 pm", "Monday, July 27 to Friday, July 31,
between 9 am and 4 pm") is an item that also dates its children, a
statement with lines under it is a head, and anything else is a leaf.
`resolve` then emits the units in order with a `walkState` per unit copied
from its parent's (the lines of one `<li>` share one), so a date context
reaches everything under it and nothing beside it.

The completion rule replaces the shape ladder that was here. A statement
head is a context for everything under it, through any number of date
contexts. A leaf carrying only a date, only a clock, or a date and a clock
completes the nearest statement above it (`nearestStmt`: the parent chain
through date contexts to the first head, or dated head whose rest is a
statement). A leaf with a statement of its own is an item of its own under
whatever date it inherits. A dated head whose statement a clock right under
it completes ("Thursday, October 8, Lane Swim cancelled" over "3:30 to
4:30 pm") is no item of its own, like a head: the clocks say when, and the
statement alone would be the whole day. A leaf with a date of its own, or
one under another date context, is a second notice, and the dated head
keeps its day. A head nothing completes is an item marked
`head-unparsed`, unless its children are only cross-references with a link
("See Outdoor Pools for more information.", "Details: Outdoor pools"),
which make it a complete item. `completeHead` emits a completed head in the
order the inverted form always had: its bare date children as date
contexts, then the statement once per range child and once for all the
single date children together ("The facility is closed, and all programs
cancelled:" over dates); a To-only child ("Until August 21"), a weekday set
and an open end are ranges here, one notice each (the ladder dropped the
first two). A clock child is emitted when the walk reaches it (`complete`),
under its own date when it carries one ("PD Day Public Swim" over "Friday,
October 2, 8:30 to 10 am") and the inherited one otherwise. `withStmt` is
the one place the parser reads a sentence the city did not write: the
statement without its trailing colon, which `trailingKwRe` does not read
past, then ", <clock>" for a clock child ("Pickleball cancelled, 11:45 am to
12:45 pm"), so "Pickleball cancelled:" over a bare date is a cancellation
too. `RawText` stays as posted: the head's line for a date completion, the
two lines for a clock completion ("Pickleball cancelled:\n11:45 am to
12:45 pm", "PD Day Public Swim - training and whale pools only\nFriday,
October 2, 8:30 to 10 am"); the composed sentence is the notice's
`Reading`, and `RawHTML` is the head's `<li>`, which contains the child. A
head's `<br>` lines are leaves under it in every case, and an `<li>` with
no list under it is a head too when its first line is a statement and
every other line a clock, with or without a date (`clocksUnderStmt`:
"Lane Swim cancelled:<br>8:30 to 9:30 am<br>9 to 10 pm"). Any other
`<br>` lines of a leaf `<li>` are items beside each other, each under
the date line before it: a line that is only a date dates the lines after
it up to the next such line ("date<br>item<br>date<br>item"), date lines
in a row date them together when each is enumerated dates
(`mergeDateLines`; with a range among them the last one dates the lines
and the others are dates of their own), and date lines with nothing after
them are items, the first included ("Friday, August 7<br>Saturday, August
8" under a closure intro is two closures).

One context is not a parent. A leaf `<li>` carrying only a date, which
completes no statement above it, is the context of the statement leaves
after it in its list (`datesSiblings`): the city writes
"<li>Monday, December 21 to Friday, January 1</li><li>The facility is
closed and all programs cancelled.</li>" where it means the second under
the first. It takes the leaves up to the first one that is not a plain
statement (a date of its own, leading or written into the sentence, a bare
clock, an `<li>` with a list under it), they become its children in the
unit list, and their notices carry `date-from-sibling`. Under a closure
intro or a closure section the date is the closure it always was and dates
nothing. Every date-only leaf in the cache's history was followed by its
statement (9 texts at 6 facilities, "See Canada Day schedule" and "The
facility is closed and all programs cancelled."), so `date-only-item` now
occurs only where no statement follows.

The census of top-level `<li>` shapes over the golden corpus's 2,042
unique blocks (head class from the walk-level parsers, children as a set;
b.md of the structural review) and what the rule does with each:

| shape | unique `<li>` | rule |
| --- | --- | --- |
| date{stmt} | 2,287 | context; the statements are items under the date |
| date+clock (leaf) | 695 | item |
| date+rest (leaf) | 438 | item |
| date{supp} | 280 | context; the cross-references are items under it |
| stmt (leaf) | 168 | item |
| date{clock} | 23 | context; the clocks are items (`possible-activity-time`), no statement above |
| date (leaf) | 12 | context of the statement leaves after it (`date-from-sibling`); an item (`date-only-item`) with none |
| date+clock{supp} | 7 | item that dates its children; its rest is a clock, so it offers no statement |
| stmt{date} | 4 | completed: the statement once per range and once for the singles ("The facility is closed, and all programs cancelled:") |
| stmt{date+rest} | 4 | `head-unparsed`; the child is an item with its own date ("Civic Holiday" over "Monday, August 3, 8 am to 4 pm, facility hours") |
| date{stmt\|supp} | 4 | context |
| stmt{date+clock} | 3 | completed: "<head>, <clock>" under the child's date ("PD Day Public Swim - training and whale pools only") |
| date{stmt{clock}} | 3 | context over a completed head: "<head>, <clock>" under the date ("Pickleball cancelled:" under "Wednesday, September 30") |
| date{stmt\|stmt{supp}} | 3 | context; the inner head is complete by its cross-references |
| stmt{supp} | 3 | complete by its cross-references, no marker ("Dogs swim free, 4:30 to 5:30 pm") |
| date+rest{stmt} | 2 | item that dates its children; its rest is a statement, so a clock child would complete it. The `<li>` this row counted, Sawmill's "Monday, July 27 to Friday, July 31, between 9 am and 4 pm", reads as a date and clock now that the clock span takes its "between", so it offers no statement |
| date{stmt{stmt}} | 2 | context over a `head-unparsed` head; the child is an item ("The 25 m pool is closed between 7:30 and 10:30 am.") |
| date{date+clock} | 2 | context; the child is an item with its own date ("June 20 to 28" over "Monday to Friday, 1:45 to 7 pm") |
| stmt{stmt} | 1 | `head-unparsed`; the child is an item ("The rink is closed from noon to 4 pm") |
| date{stmt{clock\|stmt}} | 1 | the mixed list, below |
| supp, date{stmt{supp}}, date+br | 1 each | |

Depth: 3,946 top-level nodes, 3,490 at depth 2, 32 at depth 3, none
deeper.

The mixed list is Minto's "Pickleball drop-ins:" over three clock ranges
and "Noon 1 pm" (fixture minto-recreation-complex-barrhaven/2026-09-25):
the ladder had no shape for it, so the head was `head-unparsed` and the
three clocks bare `possible-activity-time` notices. Under the rule the
clocks complete the head ("Pickleball drop-ins, 8:45 to 9:45 am", matched
to Pickleball, no effect since the head has no trigger word) and "Noon 1
pm" stays the item it was. Layouts the city has not posted are fixtures
under `enrich/testdata/corpus/invented/`: a statement over date heads over
clocks (completed through the date contexts, four exact cancellations), a
statement over date heads over items of their own (the head stays
`head-unparsed`, the items resolve on their own), a date over a statement
over clocks, a statement over mixed children (a bare date, a date and
clock, an item of its own), and a dated statement over clocks
(`dated-stmt-over-times`). `garbled-date-line` is a date that does not
parse, leading two lines and written into a sentence. `meridiem-tie` is a
time with no meridiem beside a morning and an evening slot of the same
hours. `facility-sentences` is two sentences about the facility that are
not its closure (an opening on a date, the facility open with its sauna
closed) beside a late opening. `clock-no-reading` is a closing at 12 and
a closure until 12:00. `facility-closure-one-group-copy` is a facility
closure in the special hours and under one group of three. `range-and-day`
is two date heads written as a range and a day. `list-not-under-its-item`
is a nested list inside a `<div>` and one written beside its `<li>`.
`statement-before-closure` is a cancellation and a closure in one
sentence. `date-lines-in-one-item` is an `<li>` with a date line over each
of its items, and one with two date lines over an item. Two more are not layouts but sentences, on
Canterbury's schedule: `clock-around-date` (a closure until a clock and a
closing at a clock written around a single date, the same after a range,
and "closed today until 12:30 pm") and `start-time-only` (cancellations
naming sessions by their start times, beside one with a range: one time,
two, a time with no meridiem, a time no slot starts at, a subject with two
candidates that the time narrows, and one it does not).

The `li/*` stats count what `flatten` found: `li/leaf` (a leaf `<li>` that
is an item of its own), `li/leaf-date-line`, `li/date-head`,
`li/dated-head-item`, `li/garbled-head`, `li/headless` (an `<li>` with no
text of its own), `li/date-sibling` (a date leaf made the context of the
leaves after it, not counted in `li/leaf`); per completed statement `li/head-dates` (a date-led
completion, bare date or date and clock: the inverted form),
`li/head-dated-times`, `li/head-times` and `li/head-nested` (completed
through a date context); `li/head-supplementary` and `li/head-unparsed`
for the rest. `TestFlatten` pins the units and stats for every shape
above, `TestNearestStmt` the chain, `TestCompleteHead` the notices.

## Invariants (the no-false-positive contract)

1. An Effects boolean is set only when its trigger word is in the raw text.
   The one exception is marked: a section heading ending in "added" or
   "cancelled" ("Holiday skates added") gives its word to the items under
   it that have a subject, a date and a clock and no effect of their own
   (`effect-from-heading`; the heading is the object's `section`).
2. Never pick among multiple candidates; the one exception is
   `maybeDisambiguate`, which is deterministic (unique exact slot) and
   leaves `activity-time-disambiguated`.
3. Parse failures degrade to ambiguity markers with raw text kept, or to
   `Unparsed`; nothing is silently dropped except recognized boilerplate.
4. Schedule date ranges are negative-only evidence (they exclude, never
   include) — same as the CLAUDE.md dataset gotcha.
5. Amenity scope never claims activities. "X is closed and all programs
   cancelled" (or "and programs are cancelled": `allProgramsRe` does not
   need the "all") posted under a group scopes to that group with the
   amenity noted. Posted for the whole facility, "all programs" means the part's
   programs: a class named in the cancellation resolves as a class, otherwise
   the part claims the groups whose title names it (`groupsForPart`, pool read
   as swim), otherwise nothing (`closed-part-unmatched`). A closure of the
   part alone ("The pool is closed for maintenance." at a complex) is the
   same groups' closure, not the facility's. A bare amenity
   closure (Roger Sénécal Arena) cancels nothing. A subject naming
   part of what a row runs on is an amenity for the same reason:
   `subjectNamesUnitOfActivity` narrows "Squash court 3" back off the six-court
   row it matched.
6. Dates: no year is guessed against a written weekday without a marker;
   a garbled date produces no dates at all, as a head, on a line with a
   statement (the line is unparsed) and inside a sentence, and no other
   date is looked for in its place. A weekday that agrees with a
   year more than 183 days from the anchor does not confirm it:
   `date-year-unconfirmed` (a typo'd weekday or a notice left up reads the
   same). Undated years get the marker past 210 days, a month-only end
   with no year included.
7. A clock time in a sentence is read or the notice is marked
   `time-unparsed`: a time the parser did not read still bounds what the
   city said, so the notice never takes the whole day or the activity's
   every session in its place. A start time is read only as the start of
   exactly one slot of the matched activity on the notice's dates.
8. The consumer's side: a marker costs what its `markerPolicy` row says,
   and a marker with no row is warn, so a marker from a newer parser can
   never strike or add.

## Marker vocabulary

`enrich.Markers()` is the registry of every marker the parser can emit.
`TestMarkersRegistered` checks it against the package's `amb*` constants,
enrichidx's `TestMarkerPolicyCoversParser` against `markerPolicy`, and the
corpus summary lists the registered markers the golden corpus never shows
(`silent-marker`) and fails on one it shows that is not registered. A new
marker therefore needs a row, which is where its cost gets decided.

What each costs, from `markerPolicy` (the weakest row among an object's
markers applies):

- stated: strikes (`Cancelled`, `ScopeCancelledStated`), adds, trims a
  session's time.
- likely: one tier down. A session cancellation answers `LikelyCancelled`,
  a stated scope cancellation answers only `ScopeCancelled`, an add is
  `Uncertain`, no trimmed time.
- warn: none of those; the object reaches the consumer only through
  `Warning` and `Items`.

| marker | means | costs |
| --- | --- | --- |
| `meridiem-inferred` | missing am/pm, the only reading or the one a slot confirms | stated |
| `meridiem-ambiguous` | several readings fit and no slot decides, or the slots fit two of them equally | warn |
| `time-unparsed` | a clock time not read: a start time that is the start of no slot, or of no matched activity ("Lane swim, 5 pm, cancelled"), one not in a clause of its own ("at 7 and 8 pm"), a clock after a date range, a reopening time, a single-ended time with no reading ("closes at 12", "closed until midnight") | warn; the notice is placed on no session |
| `time-start-only` | a session named by its start time ("Lane swim, 3:30 pm, cancelled"): the one slot of the activity starting then on the dates; the object's time is the slot's, its text the time as written | stated |
| `date-month-only` | an end given as a month, taken as its last day | stated; `monthOnlyEnd` keeps a scope cancellation from striking inside that month; `Item.EndInexact` |
| `date-end-unstated` | a start with no end found; the open end is the parser's, not the city's | likely; `Item.EndInexact` |
| `date-end-approximate` | an end the city gave as an estimate ("until approximately February 1"), taken as written | likely; `Item.EndInexact` |
| `date-outside-schedule` | no schedule listing the activity covers the date | stated (never reaches a strike; an add is expected there) |
| `date-garbled` | a range repaired from its ends, both weekdays agreeing; or a date that did not parse, on an object with no dates | likely |
| `weekday-mismatch` | the written weekday fits no year: a typo'd weekday or a stale year | likely |
| `date-year-unconfirmed` | more than 183 days from the anchor with only the weekday for the year (210 with no weekday, or for a month-only end with no year) | likely |
| `date-from-sibling` | the date is the list item before the notice, which carries only a date; the markup does not put one under the other | likely |
| `date-unparsed`, `date-year-ambiguous`, `date-range-invalid`, `date-only-item` | no usable date | warn |
| `activity-time-disambiguated` | one of several candidates, the only one with the exact slot (invariant 2) | stated |
| `class-title-partial` | the class names part of the title of the group it was posted under | stated |
| `activity-narrowed-to-amenity` | narrowed off a row to the courts it names | stated |
| `dog-swim-session` | a classification | stated |
| `facility-except-programs` | a facility closure with an exception ("except for programs and special events", "with the exception of", "but programs"): closed to visitors, maybe not to its programs | likely |
| `activity-typo-match` | one edit from a label | likely |
| `matched-other-group` | posted under another group | likely |
| `class-matched-by-vocabulary` | a class from the ice taxonomy, never spelled on the page | likely |
| `skating-widened-to-window` | skate siblings the notice does not name | likely |
| `head-unparsed` | the item's list head was not understood | likely |
| `effect-from-heading` | the effect word is in the heading over the item ("Holiday skates added" over "Family Skate, 1 to 1:50 pm"), not in its text | likely |
| `activity-unmatched`, `activity-multiple-candidates`, `class-unmatched`, `closed-part-unmatched`, `no-subject` | no single subject | warn |
| `no-slot-overlap` | a cancellation whose time meets no slot | warn |
| `added-time-already-scheduled` | an added time the schedule already has | warn |
| `hours-context-unknown`, `possible-activity-time`, `freeform-item` | not an effect on a session | warn |

`class-title-partial` and `activity-time-disambiguated` are stated because
every corpus instance reads correctly and both are deterministic; rated
likely they would move 356 more session-days off the strike (c.md's replay).
`weekday-mismatch` stays likely because it cannot tell a typo from a stale
year. The warn rows other than `meridiem-ambiguous`, `time-unparsed` and
`added-time-already-scheduled` never reach a strike or an add; they record
what the marker means.

## Workflow

The oracle is the golden corpus: `enrich/testdata/corpus` holds one trimmed
single-facility dataset protobuf per distinct (facility, blocks, schedule
structure) over the cache's history (2,785 fixtures, written by
`cmd/mkcorpus`), each with a `.golden` rendering of its objects and their
placement beside it, and `corpus-summary.golden` with the counts and
property lists over all of them. `enrichidx/testdata/consumer` holds what
enrichidx answers for each fixture's sessions (see `golden.Consumer`), so a
trust-rule change is a golden diff too. `go test ./...` runs the lot in
about a second.

```sh
go test ./...                                     # goldens, properties, unit tests
go test ./enrich ./enrichidx -run 'Golden|CorpusProp' -update # rewrite after a reviewed change
git diff --stat enrich/testdata enrichidx/testdata # which fixtures moved
git diff enrich/testdata/corpus-summary.golden    # what the counts and lists say
go run ./cmd/mkcorpus                             # after the cache grows, then -update
```

A change is done when its golden diff has been read in full: for a
refactor the diff is empty; for a behaviour change every changed object,
and every changed consumer answer, is classified in the commit message.
`-update` is a flag of the enrich and enrichidx test binaries only, so it
goes with `./enrich ./enrichidx`, not `./...`. The summary's lists
(undated-effect, no-effect, stray-date, far-date, head-unparsed-trigger,
unparsed, session-outside-schedule) are where a gap shows before anyone
goes looking; its hard assertion is that every effect kind fires
somewhere. The goldens depend on ottrecidx (effective date ranges, slots),
so they follow the website module the build resolves: the workspace's
under go.work, the go.mod pin otherwise; keep the pin current enough that
both agree.

The pin is at website 4389c69 (2026-12-10). It moved for ottrecidx's
`ScheduleRef.SingleDayDate` fix (website 1862bb0): in a schedule whose
range spans New Year, the dated column on the range's last day was put in
the range's first year ("Sunday, January 4" of "December 27 to January 4"
came out as 2025-01-04), so that column's slots sat a year early. Over the
635-version corpus the fix moves 18 objects in 17 versions, two texts:
Pinecrest's special-hours line "January 4, 11:30 am to 4 pm" goes from
`modified-hours` to `possible-activity-time` (the range equals a slot
published for that day; the January 3 line beside it, whose column was
always resolved correctly, already read that way), and the slot label on
Splash Wave Pool's "Lane swim, noon to 1 pm, changed to Lane swim - shared
pool" names 2026 instead of 2025. A fix in ottrecidx is a golden diff
here: read it the same way as a parser change.

The full corpus is the pre-merge check for a behaviour change, since the
fixtures do not cover anchor-only variants (same blocks and schedule, a
different source date):

```sh
go build -o ~/src/ottrec/tmp/enrich-scratch/bin/enrich-x ./cmd/enrich
# ~2 min; run under a cap (a runaway loop here once OOM'd the box)
systemd-run --user --scope -p MemoryMax=8G env GOMEMLIMIT=6GiB \
    ~/src/ottrec/tmp/enrich-scratch/bin/enrich-x -versions 0 -o out-x -format golden 2> stats-x.txt
diff -r out-before out-x                          # the same rendering the goldens use
go run ./cmd/check-coverage -versions 0           # total accounting, 0 uncovered
```

`-format golden` writes the golden rendering per version, so `diff -r`
between two runs shows exactly what a golden diff shows, placement
included; `diff` the stats files too. `cmd/check-coverage` verifies that
every word of every source block appears in some object's raw text for
that block. To inspect a marker class, write JSON per version (`-o dir`)
and sample with a few lines of python (glob the JSONs, collect notices by
marker, print facility/dateText/rawText/scope). `cmd/dump-context` shows raw
blocks with their schedule/activity/time context when you need to see what
the parser saw; `cmd/report` renders one version as HTML.

## Things that bit us already

- `parseWeekdaySet`'s range expansion once looped forever ("Monday to
  Friday") and OOM'd the machine — anything iterating weekday/date math
  deserves a bounds check and a capped corpus run.
- `foldText` removes colons; never fold before clock parsing.
- The restriction rule ("Public swim, 1 to 3 pm, 25m pool only" carries the
  restriction "25m pool only") was dead for the corpus's whole life:
  lifting the clock range out of the sentence took the commas around it
  with it, so the sentence reached the clause loop as "Public swim 25m pool
  only", one clause, and the unit test of the day pinned exactly that
  ("Aquafit, 8:05 to 9 am, cancelled" was expected to read "Aquafit
  cancelled"). 58dacdd noticed. The spans (`sentence.go`) leave the commas
  where they are, and the clause contract in `rewrite_contract_test.go`
  fails on the old join for 9 of 11 sentences.
- A pattern with `\s+` in it matched across a blanked date span. Canterbury's
  "Facility is closed between Thursday, May 21 at 5 pm and Friday, May 22
  at 5:30 pm." reached `closedAtRe` as "closed [blank] at 5:30 pm", a
  closure from 5:30 pm on both days, for as long as spans existed, and the
  string rewrites before them manufactured the same adjacency by cutting the
  date out: the May 22 evening sessions were struck and the 21st's evening
  was not. The finders now run per unclaimed segment (`segments()`), and a
  clock on an end of a range belongs to the date grammar (`pieces()`).
- The effect keyword can carry a reason after it ("cancelled due to annual
  maintenance", "closed for maintenance", "closed during the event"), and `keywordRe`/`trailingKwRe` are
  end-anchored, so without `kwReason` the effect is lost entirely and the item
  resolves scope with no effect at all. Stripping the reason also takes the
  closure word off the phrase, which is why the `allClassRe` amenity branch
  accepts a bare amenity when `Effects.Closure` is already set: without that,
  "All changerooms closed for maintenance" stopped being an amenity closure and
  became 37 class-unmatched items. Both halves were caught by the corpus diff.
- Item dates override head dates by design ("December 27, 8:30 am to 9 pm"
  under a "Winter Break" range head).
- The same block HTML can resolve differently under a different anchor year
  or schedule; don't cache on block hash alone (see matching.md).
- Stats keys are ad-hoc, not API.
- Enumeration was capped at 45 days: past it a notice got no sessions,
  `gatherSlots` fell back to every slot with no range filter, and
  `date-outside-schedule` was not checked, so three consumers disagreed
  about the same long range. The cap also hid the one long closure that
  names an activity (Kanata's "The hot tub and sauna are closed.", October
  31 to March 13). Within the cap, `explode` checked a slot's schedule range
  per weekday rather than per date, ignored a weekday restriction on a
  range, and `place` hung every session on every label and group the notice
  matched: 7,071 refs over the corpus sat on sessions no schedule publishes
  (a holiday table's label, another spelling, October 5 after the fall
  table ended), which is what the `session-outside-schedule` property
  listed. None reached /today, which only enumerates published sessions.
- "Until further notice" was a sentence flag that only set OpenEnded, so
  under a head date it gave Dates=[head] plus an open end, and enrichidx's
  `applies` reads explicit Dates first: Canterbury's "The pool is closed for
  maintenance until further notice." under "Saturday, January 24" warned on
  January 24 only and dropped out of the listings after it. Eight closures,
  247 objects over the corpus, including CARDELREC's second sentence ("All
  swim and aquafitness drop-ins are cancelled."), which never saw the flag.
- The `broad` collapse bucket compared dates, effects and "some broad
  scope", never groups, so a facility cancellation naming two groups
  collapsed into a copy posted in one of them and the other group's
  cancellation vanished: Sandy Hill and Jim Durrell's "All drop-in skating
  and ice sports, cancelled" against the skating group's "All drop-in
  skating, cancelled", CARDELREC's July 1 swim cancellation against the
  other groups' copies. 87 notices over the corpus, silent for as long as
  the bucket existed; `coveredBy` fixed it. The first cut also un-collapsed
  46 notices whose class resolved to a holiday group as well (Winter Break
  on December 5, Thanksgiving weekend on October 10), which only added
  warnings on days those groups have no sessions and a second listing on the
  activity pages; `groupMayRun` leaves out a group none of whose schedules
  can run on the notice's dates.

- `wheelchair` was dead on arrival. 647596b added it to `amenityQualifier`
  and `ramp` to `amenityCore` for St. Laurent's "The pool's wheelchair ramp
  is currently unavailable.", and the notice stayed `activity-unmatched`
  for the next year: `subjectClosedRe` left "is currently" on the subject,
  so its last token was `currently` and `isAmenity` never reached the ramp.
  Nothing checked that the phrase behind the entry resolved once the entry
  was in. The verb and the adverb now come off in the regex, the ramp
  resolves on `ramp`, and `wheelchair` is gone, with `dance` (the studio
  resolves on `studio`). `TestVocabularyMotivation` is the check: a row
  whose entry changes nothing fails, so an entry that never fired fails
  the day it is added.
- The `<li>` walk was a ladder of eight shapes, each an all-or-nothing
  predicate over a head's children, tried in a fixed order. A layout the
  city had not posted before fell to the last rung, `head-unparsed`, and its
  children lost the head's context: a cancellation stated once in the head
  was lost for every child. Three incidents were new rungs (a statement over
  clocks, c531ea9; over a date and clock, 7132ea1; a date head carrying more
  than a date, 647596b), and a mixed list (Minto's "Pickleball drop-ins:"
  over three clocks and "Noon 1 pm") matched no rung at all. The completion
  rule under "The list walk" replaced it.

- A date followed by a range's joiner was read as that one day when the
  end did not parse. Deborah Anne Kirwan's "Monday, December 21 to
  Wednesday, December 23,1:30 to 8:15 pm" was December 21 with a freeform
  phrase, "Saturday, January 2,11 am to 2:45 pm" every Saturday (the day
  did not parse either, so the line was a weekday set), and Tom Brown's
  "December 14 until approximately February 1" December 14, over a
  cancellation for seven weeks: the facility warned on one day and not at
  all after it. Nothing struck on the wrong dates, since none of the four
  had an effect on a session. The words now end at a comma, the hedge is
  read, and a date-like leftover after an untaken joiner is garbled.
- The "all drop-ins cancelled" branch emitted without the sentence's
  clocks, so "All drop-ins cancelled, 9 am to noon" would have cancelled
  the day. No text in the cache's history has both (the full-corpus diff
  of the fix is empty apart from Tom Brown); found reading the branch for
  Tom Brown's sentence.

- The relation of a notice's time is the best over the slots it touches,
  and every touched slot's sessions hung on the notice. enrichidx strikes a
  session when its notice's relation is exact or covers, so a slot the
  time only overlapped was struck with the one it named: Richcraft's
  "Pickleball - rotations (recreational), 6:30 - 7:30 am, ..., cancelled"
  struck the 7 to 8 am session of the same row, and Walter Baker's "Hot
  tub, 1 to 9 pm, closed" the 7:30 am to 2 pm one. 17 session-days over
  the cache, all but one in October and November 2026, when Richcraft and
  CARDELREC ran overlapping slots of one activity. Found while writing the
  start-time reader, which had to keep a named session off its
  neighbours. A cancelling notice with an exact or covering time now
  takes only the slots inside the time.

- A time the finders did not read was dropped, and the notice applied
  without it. "Lane Swim, 3:30 pm, cancelled" left "3:30 pm" in the
  subject, the subject still matched the row by its tokens, and with no
  clock the cancellation took every Lane Swim session of the day, struck
  by /today with no marker. The parser before the rework did the same; the
  city wrote almost none until October 2026 (Sawmill Creek's "Strength
  and balance - older adult, 11:30 am, cancelled", Lansdowne's "Roller
  skating, 6:15 and 7:20 pm, cancelled", both right only because the row
  had no other session that day). 7f29965 moved "X and Y pm" into the same
  hole by no longer reading it as a range. `time-unparsed` closes it: the
  sentence is marked and takes no session.
- The per-segment finders lost a clock written after a date. "The women's
  changeroom will be closed on Thursday, October 15 until 3 pm." has the
  date between "closed" and "until 3 pm", so `closedUntilRe` matched in
  neither segment and the closure was the whole day; the string rewrites
  before 0ca588a read it by cutting the date out, which is also what read
  Canterbury's range wrongly. A single-ended pattern now reads around a
  span of whole days and no other (`bridgedSingleEnded`), and a clock left
  after any other date is `time-unparsed`. The corpus had no instance on
  September 30; the first came two weeks later.

- A dated statement over clocks was emitted twice. The walk completed
  "Thursday, October 8, Lane Swim cancelled" with each clock under it and
  still emitted the head as an item of its own (`resolve`'s `uItem` case):
  a cancellation with no clock, which takes every session of the day, so
  four Lane Swim sessions were struck where the list names two. A
  statement head was never emitted beside its completions; the dated one
  was. No list in the cache has the layout (the census's one
  `date+rest{stmt}` row reads as a date and clock); found reading the walk.
  The same statement with its clocks on `<br>` lines of one `<li>` was the
  whole-day cancellation again, beside clocks with no subject: the lines
  of a leaf `<li>` were siblings whatever they said.

- A garbled date was read again, and the second reading found a date.
  Only a head with lines under it kept the `garbled` reading; a line with
  a statement of its own went to `processItem` as a line with no date, and
  `findEmbeddedDate` skipped the garbled start and parsed the garbled
  date's last words: "Tuesday, October 5 to 9 Thursday, October 8: Lane
  Swim cancelled" was a cancellation on October 8 alone, rated stated,
  with the other words of the date in its subject. A date written into a
  sentence went the same way. Invariant 6 said garbled heads produce no
  dates and held for heads only. No line in the cache is led by a garbled
  date with more after it (Glen Cairn's is a head).

- A time with no meridiem was `meridiem-inferred` whenever its first
  reading met a slot, and the first reading is the morning one. "Lane
  Swim, 8:30 - 10:00, cancelled" beside an 8:30 to 10 am slot and an 8:30
  to 10 pm one struck the morning session, rated stated, though the
  evening reading is as exact: the loop over the readings replaced the
  best only on a strictly better relation and never noticed an equal one.
  matching.md had the rule right ("if exactly one ..."). No activity in
  the cache has both slots on a day a notice with no meridiem names.

- `facilityRe` was "facility", anything, then a closure or an opening word.
  "The facility will open on Saturday, October 10." was a facility closure
  on the 10th, and "The facility is open but the sauna is closed." a
  facility closure: with an empty phrase both answer the implied scope
  tier, a likely-cancelled warning on every session of the day. Every
  sentence the pattern matched in the cache has the closure word right
  after the facility and its verb ("is", "will be", "will", none), and
  every opening is "will open at <clock>", so the pattern now says that.

- A single-ended time with no reading was claimed and dropped. "The
  facility will close at 12." has no reading, since a bare 12 is noon or
  midnight, and neither has midnight or "13:00"; the mention's span was
  claimed all the same, so `unreadClock` did not see the time, and the
  closure was the whole day's, at the implied scope tier. Invariant 7 held
  for every clock except the ones the single-ended patterns matched. The
  same clock on an end of a date range stayed in the date's text and the
  end day was whole. The cache has none.

- The days of a range were counted in hours. `allDates` took the time
  between the ends over 24 hours, plus one, and the day daylight saving
  time starts is 23 hours long: "March 2 to 15" was 13 days, without March
  15, and a range from the short day to the next was one day. `explode`
  and `gatherSlots` enumerate through it, so a cancellation over such a
  range left its last day's sessions off the notice; the notice's own
  range was right, so the day still warned. A range across both clock
  changes (Kanata's October 31 to March 13) comes out even, and no range
  in the cache with sessions on it crosses the one in March alone. The
  days are stepped by calendar day now (`TestDaysAcrossDST`).

- `coveredBy` checked only the groups a special hours notice names, and a
  closure of the whole facility names none, so "The facility is closed and
  all programs cancelled." collapsed into a copy posted under one group:
  the stub is ignored, the survivor sits at that group, and the facility's
  other groups had no warning and no cancellation for the day. The cache
  has it three times (Heron Road on December 5, Jack Purcell's "Friday,
  April 3, closed" in two fixtures); each time the other group had a copy
  of its own in other words, so the loss was a tier and not the notice:
  Heron Road's gymnasium sessions answered the implied tier under a
  special hours notice that states the cancellation. A closure or a
  cancellation naming no group now needs a copy in every group that may
  run on its dates, and survives beside the copies otherwise.

- A date written as a range and a day lost the day. "October 6 to 8 and
  10" read the "and 10" as a third date of a range, which resolves from
  its first two, so the head was October 6 to 8 and its cancellation did
  not apply on the 10th; "October 6 and 8 to 10" stopped at the "and"
  (the 8 could be an hour) and was October 6 with "and 8 to 10" for a
  statement. Neither had a marker. Both are garbled now: no dates, and
  the notices under them warn on every day. No date in the cache is
  written either way.

- A nested list that was not its `<li>`'s own child was dropped. The head
  text of an `<li>` leaves out the lists under it at any depth, and
  `listItems` read only the lists that were direct children, so
  "<li>Thursday, October 8<div><ul>...</ul></div></li>" and a list
  written beside its `<li>` ("<li>date</li><ul>...</ul>") lost their
  items: the date was a `date-only-item` and the cancellations under it
  were in no object, which is the one thing total accounting forbids, and
  the offsets of the `<li>`s after them were another `<li>`'s.
  `check-coverage` would have reported the block, on the next corpus run;
  the website runs the parser with no such check. The cache has neither
  markup.

- "between <date> and <date>" in a sentence is read as two dates, each
  resolved to the year nearest the anchor, and then called a range. Read
  in June, "closed between November 3 and February 1" is November of this
  year to February of this year: a range that ends before it starts, with
  no marker, which `applies` finds on no day, so the closure warned
  nowhere. `findEmbeddedDate` now returns such a range as no dates and
  `date-range-invalid`. The cache's ranges of the kind carry their years
  (Brewer's pool) or lie within a week (Canterbury).

- "until October" with no year is the first October ending on or after
  the anchor, so a notice left up past its month jumps a year: read on
  November 2, "The facility is closed until October." is closed until
  October 31 of the next year, marked `date-month-only` and nothing else,
  which is rated stated. Every other date with no year is marked
  `date-year-unconfirmed` past 210 days from the anchor; the month-only
  end was not. It is now.

- "<subject> is closed" took everything before the closure word as the
  subject. "Lane swim is cancelled while the pool is closed." had the
  subject "lane swim is cancelled while the pool", which ends in an
  amenity noun: an amenity closure placed at the facility, the
  cancellation gone, and the notice tier for the day, with no warning on
  the group it was posted under. A sentence whose words before the
  closure hold an effect word is two statements and is unparsed, which
  always warns and shows in the residue. No sentence in the cache has
  one.

- Only the first line of an `<li>` was a date context. "Saturday, August
  8<br>Public skating cancelled<br>Sunday, August 9<br>Family skating
  cancelled" in one `<li>` dated both cancellations Saturday and left
  "Sunday, August 9" a date with nothing said about it: a cancellation on
  the wrong day, struck there and not warned of on its own. A paragraph
  written the same way was read line by line and came out right. The
  first line was also a context whenever a line followed it, so a second
  date line was under it and "Friday, August 7<br>Saturday, August 8"
  under a closure intro closed the 8th alone. A date line in the first
  position of a leaf `<li>` occurs once in the cache, and none later.

## Next steps

The implementation queue from the structural review (approaches.md
"Structural review"). One entry per commit series, in this order, each
behind the oracle: `go test ./...`, the golden diff read in full, `go vet`,
and for behaviour changes the full-corpus rendering diff against the
previous entry plus `check-coverage -versions 0`. Notes updated in the same
commit. "corpus" is the 497-version full run; "golden" the fixture corpus.
Parser logic runs on Fable, the rest on Opus.

| # | entry | contains | expected effect | website |
| --- | --- | --- | --- | --- |
| 0 | notes | this queue and the decisions in approaches.md | none | |
| 1 | oracle bookkeeping | website go.mod pin bumped so the goldens pass with `GOWORK=off`; golden renderer out of the test file; `cmd/enrich -format golden`; the corpus diff becomes `diff -r` of that rendering, placement included; Workflow below rewritten around `go test` | empty | |
| 2 | O4 consumer golden | per fixture, sessions enumerated over the schedules' effective ranges in a window around the anchor (via ottrecidx, not a copy of /today); `ScopeCancelled`, `ScopeCancelledStated`, `Session`, `Added`, `Warning` written for non-empty answers into `enrichidx/testdata` | empty | |
| 3 | C1 | `enrich.Markers()` registry; `time-change-unparsed` removed; `markerPolicy` table, `LikelyCancelled`, `AddedSession.Uncertain`; O3 property "every marker occurs or is listed"; `class-title-partial` and `activity-time-disambiguated` stated, `weekday-mismatch` likely | 0 objects; O4: ~140 session-days struck to likely, 16 adds uncertain, 2 dropped | bump; `today.go` strikes on `LikelyCancelled`, a chip for `Uncertain` |
| 4 | F3c + F3d | coverage check in `collapse` (a special_hours notice survives when no survivor covers its groups); effect kinds folded in the key | 248 objects, 96 versions; 133 cancellations survive, 320 session refs return; `session-outside-schedule` 37 to 50 until entry 6 | |
| 5 | E4 | "until further notice" under a single head date is a From; the flag lifted to item level | 246 objects, 120 versions, 8 texts; 47 warning raises, 0 strike changes | |
| 6 | E3a + E3b + F10 + placement provenance | `slotInfo` carries its schedule; `explode` clips per date; no fixed cap (bounded at 366 days); `explode` and `gatherSlots` honour `Weekdays`; a session hangs only on the label whose schedule produced the slot | 3 objects (Kanata) plus tree: -66 refs, +18; `session-outside-schedule` to 0 | |
| 7 | E1b + E1c | a weekday-agreed resolution more than 183 days from the anchor is marked; a range containing the anchor wins | 0 objects; anchor-shift tests | |
| 8 | E2a + "until <Month>" | `date-end-unstated` marker, row likely; `findEmbeddedDate` takes a bare month as a month-only To | 251 objects gain the marker; "closed until October" count read at landing | bump; chip falls back to `DateText` for `date-end-unstated` and `date-month-only` |
| 9 | A1 compat | `sentence{src, spans}`, span finders, `remainder()` with the old comma rules written down; wrapper tests rewritten to spans | empty, stats byte-identical | |
| 10 | B2 + F11 | `reading`, `flatten`, `resolve`, `completeHead`; To-only and weekday children complete a head as ranges do; four invented fixtures; `li/*` stats kept | 7 objects, 1 version (Minto mixed list) | |
| 11 | F2 + colon | `RawText` verbatim, `reading` field (`Object.reading = 26`); the completion strips the trailing colon; `RawHTML` no longer repeats the child; `dedupeKeys` keys on the reading | 121 objects, 27 versions, `raw_text` only | bump; `pre-line` on the activity change text |
| 12 | A1 natural + A2-lite + F12 | commas are boundaries, preposition absorbed; typed clause list; the bare "only" restriction rule (text as written); `rewrite_contract_test.go`; `clockRangeRe` takes "and" only after "between"; the walk hands `processItem` the reading | 372 objects, 256 versions, 12 texts, all modifications; 130 heritage hours objects become `modifiedHours` | |
| 13 | per-segment finders | no pattern crosses a claimed span; the two-sided span with a clock on each end (Canterbury) | 1 fixture | |
| 14 | D2 + `allProgramsRe` + `facility-except-programs` | `resolveClosureSubject` with kind and reason and `subject/closure/<reason>` stats; part, grammar and other-facility variants; "programs are cancelled" without "all"; mkcorpus keeps every facility's name; the marker (row likely) for a facility closure with an "except" clause | refactor 0; then 1,701 objects in 487 versions (1,508 placement); no strike changes | bump |
| 15 | D3 | motivation table with a `want` column, 58 rows; 85 dead entries deleted | empty | |

Deferred, in the order they would be taken up: the A2 dispatcher with E6's
span type and B1-strict (after entry 14, decided on what the A1 natural
review shows); E2b end kind on the DateSpan; F1b content ids (when a
consumer keeps ids across versions); F3b guarded collapse (if double
listing is wanted gone); C2 (if a second consumer appears); the
`weekday-mismatch` split into typo and stale year (when drift appears in
O3's far-date list). The LLM residue pass (approach C in approaches.md)
stays on hold.

After the queue, from the versions later than the golden corpus (October
to December 2026, 134 versions) and claude-qc's audit of 2026-12-09. Same
form as the queue; "corpus" is the 631-version full run, each entry
against the one before it.

| entry | contains | effect | website |
| --- | --- | --- | --- |
| corpus refresh | `cmd/mkcorpus` and `-update` to 2026-12-08 | 274 new fixtures, none changed | |
| `washrooms` | back in `amenityCore` with its row (Ron Kolbus) | 46 objects, 46 versions, 1 text | bump |
| date grammar | a word ends at a comma; a hedged range end, `date-end-approximate` (likely, `Item.EndInexact`); a date-like leftover after an untaken joiner is garbled; "closed daily"; a time-of-day word beside a clock; the clock on "all drop-ins cancelled" | 26 objects, 11 versions, 6 texts (Deborah Anne Kirwan, Tom Brown) | bump |
| a date beside its statement | `datesSiblings`, `date-from-sibling` (likely) | 100 objects, 16 versions, 9 texts; `date-only-item` 50 to 0 | bump |
| start times | `claimStartTimes`, `sessionsByStart`, `time-start-only` (stated) | 169 objects, 61 versions, 7 texts; `time-unparsed` 122 to 15; 8 session-days struck again | bump |
| a clock line with a keyword | `clocksAndKeywords` for `onlyClocks` | 290 objects, 53 versions, 1 head (Walter Baker's PD Day); 2 sessions added | bump |
| an effect in a heading | `sectionKw`, `effect-from-heading` (likely) | 4 objects, 1 version (Bernard Grandmaître); 4 uncertain adds | bump |
| "see ... hours", "closed during" | `seeRe`, `kwReason` | 13 objects, 13 versions, 3 texts (Kanata, Richcraft) | bump |
| overlapped slots | a cancelling notice with an exact or covering time keeps only the slots inside it | 274 objects, 60 versions, 10 texts; 17 session-days lose a strike | bump |

- The residue of those versions, each read and left: Kanata's "All
  aquafit classes cancelled." is `class-unmatched`, which is right (the
  table had no aquafit row while the pool was closed). Reading "classes"
  as "drop-ins" sends it through the partial-title rule, and "aquafit"
  is half of the swim group's title, so the whole swim group was
  cancelled, rated stated. The same would happen today to "All aquafit
  drop-ins cancelled" at a facility with no aquafit row; no text in the
  cache does it. Nepean's "Lane swim - 50m short course, 8:30 am to 1 pm,
  added (long course cancelled)" has no effect: two effects for two
  activities in one clause. The parenthetical's words pull the subject to
  the long course row, where the notice hangs with no effect; with
  "added" alone it is an exact add of the short course, so reading it
  needs the parenthetical as a second notice with the first one's clock. Walter Baker's PD Day head written as a paragraph
  over the list of dates (24 versions): a paragraph heads the list after
  it only as a closure intro, and making it a head would also change
  Terry Fox's "The facility is not available on the following dates:",
  whose intro is the undated closure in the summary's undated-effect
  list. Sawmill Creek's "All swims at reduced capacity" (a restriction
  with no comma, and "swims" is no stem). The heritage sites' "the
  museum" stays unmatched by decision (matching.md).

From a review of the parser on 2026-12-09, for inputs the cache does not
have: each was read off the code and reproduced on a fixture before it was
fixed. Same form; "corpus" is the 631-version full run.

| entry | contains | effect | website |
| --- | --- | --- | --- |
| a dated statement over clocks | a dated statement head completed by a clock right under it is not an item of its own; `invented/dated-stmt-over-times` | empty | |
| clocks on `<br>` lines | `clocksUnderStmt`: a leaf `<li>` of a statement and clock lines is a head over them | empty | |
| a garbled date beside a statement | the line is `unparsed/date-garbled`; a garbled date in a sentence is found, with no dates; `invented/garbled-date-line` | empty | |
| a meridiem two slots fit | a reading the slots confirm no better than another is `meridiem-ambiguous`; `invented/meridiem-tie` | empty | |
| the facility sentence | `facilityRe` takes the closure word right after the facility and its verb; `facilityOpensRe` needs a clock; `invented/facility-sentences` | empty | |
| a single-ended time with no reading | `claimSingleEnded` reports it and `edgeClock`'s caller marks the spec: `time-unparsed`; `invented/clock-no-reading` | empty | |
| the days of a range | `allDates` steps by calendar day; `TestDaysAcrossDST` | empty | |
| a facility closure and its group copies | `coveredBy` wants a copy in every group for a closure or cancellation naming none; `invented/facility-closure-one-group-copy` | 50 objects, 25 versions, 2 texts (Jack Purcell, Heron Road); 25 special hours notices survive | bump |
| a range and a day in one date | `parseLeadingDate` reads "A to B and C" and "A and B to C" as garbled; `invented/range-and-day` | empty | |
| a list not under its item | `listItems` finds a nested list at any depth, and one written beside its `<li>`; `TestNestedLists`, `invented/list-not-under-its-item` | empty | |
| a range that ends before it starts | `findEmbeddedDate` returns it with no dates, `date-range-invalid`; `TestEmbeddedRangeInverted` | empty | |
| a month-only end far off | `date-year-unconfirmed` past 210 days for "until <Month>" with no year | empty | |
| a statement before a closure | `subjectEffectRe`: an effect word in a closure's subject leaves the sentence unparsed; `invented/statement-before-closure` | empty | |
| date lines in one item | every date line of a leaf `<li>` dates the lines after it; `mergeDateLines`; `invented/date-lines-in-one-item` | empty | |

- Read in the same review and left, none of them in the cache:
  - "The facility will open from 9 am to 5 pm." is a facility closure
    with the clock range: the opening words stand for a late opening, and
    with a range they state hours. The implied tier lands on the sessions
    inside the hours.
  - "between <date> and <date>" could be resolved as a range
    (`resolveRange`, both ends in one candidate year) and would then read
    "between November 3 and February 1" where it is now
    `date-range-invalid`.
  - "Lane Swim cancelled, see the holiday schedule" is a see-schedule
    notice and nothing else: `seeRe` is tried first and takes the
    sentence. It warns at the changes tier, and the cancellation is not
    recorded.
  - A child of a list that is neither an `<li>` nor a list (a `<div>`,
    bare text) is in no object.
  - An object's id hashes the facility, the group, the block and the
    sequence, not the source, so special hours and notifications with the
    same HTML give each id twice. The two parse alike, so a consumer
    indexing by id loses nothing but the second source; putting the
    source in the hash renumbers every id.

Done since the first corpus run (verified against the full corpus, not
fixtures): single-ended times ("closed until noon" OpenStart, "will end at
6 pm" OpenEnd + TimeChange), per-sentence parsing of multi-sentence items
(sibling unparsed records suppressed), guarded edit-distance-1 typo matching
(`activity-typo-match`), the unit-of-a-row narrowing below, bare date+clock items resolved as facility hours
only outside schedule_changes blocks and only when not slot-exact/short
(`possible-activity-time`), cross-group fallbacks for wrong-group postings
(`matched-other-group`, `class-title-partial`), garbled-range repair with
double weekday validation, and inverted-form items with mixed range/single
date children. The driving check: `dump-residue` output should contain no
items mentioning cancellation.

Also done: the `skatings` stem and the `iceClassVocab` fallback (matching.md).
Corpus effect, 444 versions and 131,631 objects: exactly 18 objects changed,
all Tom Brown's `All drop-in skatings, cancelled` losing `class-unmatched` and
gaining their slot; `amb/class-unmatched` 76 → 58, those 18 moving to
`scope/group`. The vocabulary fallback itself fired **zero** times, so it is
an untested guard, and `claude-qc`'s `city-ice-class-vocabulary` is what will
say when the city's vocabulary drifts past it.

The skate widening (matching.md) is separate and does change output: 12 objects
over the corpus, in 2 cases, each marked `skating-widened-to-window`. It is
gated on a clock being present and on the widening actually changing the slot
set — `touchedBy` replays what `emitTimesWithSlots` would report, because the
unguarded version marked 2,549 objects to change 12.

The part-of-facility scoping (`groupsForPart`, `namesPartOfFacility`,
`closed-part-unmatched`) is the newest, and it fixes the same kind of
over-application one level up. A facility-level cancellation naming a part
(`Squash and racquetball courts are closed and all drop-ins cancelled.`,
`The pool is closed and all programs cancelled.`) resolved to the whole
facility, and since /today's stated tier strikes those, every session at Bob
MacQuarrie showed cancelled for the squash closure, September 14 to October 5.
Three routes led there and all three are closed:

- the `subjectClosedRe` cancelled case widened a facility-level item to the
  facility; it now takes the named class, else the part's groups, else nothing
- `subjectIsFacility` accepts `pool` (and `arena`, `rink`) as the facility,
  right for Deborah Anne Kirwan Pool and wrong for a complex; an item whose
  generic subject names a proper subset of the groups is now a part,
  group-posted items included (Bob MacQuarrie's July 1 swim-group copy was
  facility-wide). The first cut applied that only when the item cancelled,
  so a closure alone ("The pool is closed for annual maintenance.") stayed a
  facility-wide changes warning on the gym, the arena and the weight room
  at 15 complexes for another year; the resolver applies it to both
- `resolveClass`'s facility path recorded no groups for activities it matched
  by class, so placement found no node and hung the object on the facility,
  where a scope phrase reads as the whole facility (Richcraft's
  `All swim drop-ins are cancelled.`, September 8 to 27); it now records them,
  and a facility-level class matching nothing is `NONE` rather than a scope
  phrase

Corpus effect, 485 versions: **279 objects changed and nothing was added or
removed**; the only fields that moved are placement, `time`, `amenity` and
`matchQuality`, and the only stats that moved are `scope/facility` 27,853 →
27,646, `scope/group` 29,979 → 30,111, `scope/class` 1,074 → 1,149.
check-coverage still reports 0 uncovered blocks over 63,212. Replaying /today's
marks over every version (`claude-qc/scratch/strikediff`), 541 sessions lose a
strike and none gains one or changes tier; every one is a session in a group
the notice did not name, except two `Sauna` rows in Richcraft's swim group
that `all swim and aquafitness drop-ins` does not name either. The new marker
fires nowhere on the corpus: Plant's `The pool and gymnasium are closed ...`,
the one list of parts, claims the swim group and skips the gymnasium, which
has no drop-in group there.

The group-title match is conservative by construction: every significant word
of the part must be in one title (`therapeutic pool`, `arena` match nothing),
and pool→swim is the one synonym, the only one the corpus needed. A
facility-level `The arena is closed and all programs cancelled.` at a complex
would now degrade to a notice rather than strike the skating.

The unit-of-a-row narrowing (`subjectNamesUnitOfActivity`,
`activity-narrowed-to-amenity`) came before, and it fixes a real
over-application rather than adding a marker. The city closes some of the
courts a single drop-in row runs on, the matcher lands on the row, and the
notice closed the whole row: Bob MacQuarrie's open-ended
`Squash court 3 is closed until further notice.` carried **93 slots** against
`Squash courts 1, 2, 3, 5, 7 and 9` on the newest version, so /today struck
every squash session for as long as the city left the notice up.

Corpus effect, 445 versions: **42 objects changed, in 42 versions, and nothing
else moved.** `scope/activity` 14,335 → 14,293 and `scope/amenity` 2,855 →
2,897, the same 42 either way; no object was added or removed; the only fields
that changed anywhere are the four this rule touches (`ambiguities`,
`amenity`, `matchQuality`, `time`). check-coverage still reports 0 uncovered
blocks over 58,405.

The 42 are one defect at two facilities, 21 versions each:

| facility | notice | row | slots dropped |
| --- | --- | --- | --- |
| Bob MacQuarrie | `Squash court 3 is closed until further notice.` | `Squash courts 1, 2, 3, 5, 7 and 9` | 15, then 93 once the fall table landed |
| Walter Baker | `Squash courts 3 and 4 are closed until further notice.` | `Squash Courts 2, 3, 4, and 5` | 7 |

**Do not gate this on the typo flag.** The two reach the row by different
routes: MacQuarrie through the edit-distance pairing of court with courts,
Walter Baker through the plain token-subset match, which carries no marker at
all. A first cut keyed on `activity-typo-match` and would have fixed half of
it. The test in `match_test.go` pins both shapes for that reason.

The negative cases matter as much: Nepean Sportsplex publishes `Squash court 3`
as a row of its own beside `Squash - courts 1, 2, and 4`, and closing that one
really does close the drop-in. The rule needs the subject's numbers to be a
**non-empty proper subset** of the row's, and the subject to be `isAmenity`, so
a subject naming every unit the row runs on, no units at all, or an age range
(`hockey 50+`) all still scope to the activity.
