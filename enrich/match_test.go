package enrich

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ottrec/scraper/schema"
)

// TestStemSkatings covers the Tom Brown Arena spelling: one item of a December
// list writes "skatings" where its siblings write "skating", and before the
// stem the whole notice resolved to class-unmatched.
func TestStemSkatings(t *testing.T) {
	for _, s := range []string{"All drop-in skating", "All drop-in skatings", "all skates"} {
		ts := tokenSet(s)
		if len(ts) != 1 || !ts["skate"] {
			t.Errorf("tokenSet(%q) = %v, want {skate}", s, ts)
		}
	}
}

// TestIceClassVocab pins the hard-coded taxonomy. It fires on no version of the
// dataset so far, so this is the only coverage it has; claude-qc's
// city-ice-class-vocabulary is what reports drift in the city's own tables.
func TestIceClassVocab(t *testing.T) {
	covers := func(seg string, act string) bool {
		st, at := tokenSet(seg), tokenSet(act)
		for _, v := range iceClassVocab {
			if v.Selects(st) && v.Covers(at) {
				return true
			}
		}
		return false
	}
	for _, tt := range []struct {
		seg, act string
		want     bool
	}{
		// every activity label an "ice sports" group has ever published
		{"ice sports", "Hockey 35+", true},
		{"ice sports", "Pick-up hockey 50+", true},
		{"ice sports", "Child hockey (6 to 12 years)", true},
		{"ice sports", "Ringette (10 to 14 years)", true},
		{"ice sports", "Stick and puck - youth and adult (13+)", true},
		{"ice sports", "Stick & Puck Preschool/Child (3 to 12 years)", true},
		{"ice sports", "Figure skating", true},
		{"ice sports", "Speed skating (6+)", true},
		// the city files these under skating, so an "all ice sports" notice
		// must not reach them
		{"ice sports", "Public skating", false},
		{"ice sports", "Family skate", false},
		{"ice sports", "Adult 18+ skating", false},
		{"ice sports", "Skating 50+", false},
		// "all skating" takes every skate variant, and nothing else
		{"skating", "Public skating", true},
		{"skating", "Family skate", true},
		{"skating", "Adult skating (ages 18+)", true},
		{"skating", "50+ skate", true},
		{"skating", "Figure skating", true},
		{"skating", "Pick-up hockey 18+", false},
		{"skating", "Ringette (10 to 14 years)", false},
		// a segment naming neither class selects nothing
		{"swimming", "Lane swim", false},
		{"gymnasium sports", "Basketball", false},
	} {
		if got := covers(tt.seg, tt.act); got != tt.want {
			t.Errorf("class %q covering %q = %v, want %v", tt.seg, tt.act, got, tt.want)
		}
	}
}

// testMatcher builds a groupMatcher from plain labels, the way
// newGroupMatcher does from the dataset, so match/split behaviour can be
// exercised without an ottrecidx index.
func testMatcher(labels ...string) *groupMatcher {
	m := &groupMatcher{label: "Drop-in schedule - test"}
	for _, l := range labels {
		e := &actEntry{name: foldText(l), labels: []string{l},
			folds: map[string]bool{}, toks: map[string]bool{}}
		e.folds[foldText(l)] = true
		for _, t := range tokens(l) {
			e.toks[t] = true
		}
		m.acts = append(m.acts, e)
	}
	return m
}

func TestSubjectParts(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want []string
	}{
		{"Figure skating and hockey 35+", []string{"Figure skating", "hockey 35+"}},
		{"Family skating, public skating and figure skating",
			[]string{"Family skating", "public skating", "figure skating"}},
		{"Weight and cardio room", []string{"Weight", "cardio room"}},
		{"Public skating", []string{"Public skating"}},
		{"", nil},
	} {
		got := subjectParts(tt.in)
		if len(got) != len(tt.want) {
			t.Errorf("subjectParts(%q) = %v, want %v", tt.in, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("subjectParts(%q) = %v, want %v", tt.in, got, tt.want)
				break
			}
		}
	}
}

// TestMatchActivityParts is the split's real contract: it must fire on a phrase
// naming several activities and stay out of the way everywhere else, above all
// on a single activity whose own label contains "and".
func TestMatchActivityParts(t *testing.T) {
	for _, tt := range []struct {
		name      string
		labels    []string
		phrase    string
		wantSplit bool
		wantActs  []string
	}{
		{
			// the case this exists for: the phrase's tokens are a superset of
			// "Hockey 35+" and so match it alone, while the age qualifier
			// keeps "Figure Skating (6+)" out
			name:      "bernard grandmaitre",
			labels:    []string{"Figure Skating (6+)", "Hockey 35+", "Hockey 50+", "Speed skating (6+)"},
			phrase:    "Figure skating and hockey 35+",
			wantSplit: true,
			wantActs:  []string{"Figure Skating (6+)", "Hockey 35+"},
		},
		{
			name:      "three activities separated by comma and and",
			labels:    []string{"Family skating", "Public skating", "Figure skating"},
			phrase:    "Family skating, public skating and figure skating",
			wantSplit: true,
			wantActs:  []string{"Family skating", "Figure skating", "Public skating"},
		},
		{
			// one activity whose label contains "and", and the phrase names it
			// exactly, so it is not a list however many neighbours it has
			name:   "weight and cardio room",
			labels: []string{"Weight and cardio room"},
			phrase: "Weight and cardio room",
		},
		{
			// the over-reach this nearly shipped with: "Cardio and strength"
			// is one activity and the facility also runs a separate Strength,
			// so splitting cancelled a row the notice never named
			name:   "cardio and strength beside a separate strength",
			labels: []string{"Cardio and strength", "Strength", "Yoga"},
			phrase: "Cardio and strength",
		},
		{
			name:   "step and strength beside a separate strength",
			labels: []string{"Step and strength", "Strength 50+", "Cardio and strength"},
			phrase: "Step and strength",
		},
		{
			// same shape, matched by token set rather than spelling
			name:   "cardio and strength, different case and punctuation",
			labels: []string{"Cardio and Strength", "Strength"},
			phrase: "cardio and strength",
		},
		{
			// parts are ambiguous across two stick-and-puck rows
			name:   "stick and puck with two rows",
			labels: []string{"Stick and Puck - Preschool and Child (3 to 12 years)", "Stick and Puck - Youth and Adult (13+)"},
			phrase: "Stick and Puck - Preschool and Child (3 to 12 years)",
		},
		{
			// only one stick-and-puck row: the parts all resolve to it, so the
			// union is no bigger than the whole-phrase match
			name:   "stick and puck with one row",
			labels: []string{"Stick and Puck - Preschool and Child (3 to 12 years)"},
			phrase: "Stick and Puck - Preschool and Child (3 to 12 years)",
		},
		{
			// a part naming nothing in the schedule refuses the whole split,
			// rather than cancelling the half that did match
			name:   "one part unmatched",
			labels: []string{"Public skating"},
			phrase: "Public skating and pickleball",
		},
		{
			name:   "single activity, no split possible",
			labels: []string{"Public skating", "Family skating"},
			phrase: "Public skating",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fc := &facCtx{out: &builder{Stats: map[string]int{}}}
			b := &blockCtx{facCtx: fc, grp: testMatcher(tt.labels...)}
			fc.matchers = []*groupMatcher{b.grp}
			wq, whole, _, _ := b.matchActivityWhole(tt.phrase)
			_, acts, _, _, _, ok := b.matchActivityParts(tt.phrase, wq, whole, true)
			if ok != tt.wantSplit {
				t.Fatalf("split = %v, want %v (whole matched %v)", ok, tt.wantSplit, actNames(whole))
			}
			if !ok {
				return
			}
			got := actNames(acts)
			if len(got) != len(tt.wantActs) {
				t.Fatalf("split acts = %v, want %v", got, tt.wantActs)
			}
			for i := range got {
				if got[i] != tt.wantActs[i] {
					t.Fatalf("split acts = %v, want %v", got, tt.wantActs)
				}
			}
		})
	}
}

// TestMatchActivityPartsAcross covers a list naming activities of more than
// one group: under a group, a part with no match there resolves among the
// sibling groups; for the whole facility, each part resolves across all of
// them. A part is never picked from candidates, and the posted group's own
// match is never passed over for a sibling's.
func TestMatchActivityPartsAcross(t *testing.T) {
	const skating, ice, other = "skating", "ice sports", "other"
	type group struct {
		label string
		acts  []string
	}
	sandyHill := []group{
		{skating, []string{"Public skating", "Family skating"}},
		{ice, []string{"Hockey - youth (13 to 17 years)", "Figure skating (6+)", "Speed skating (6+)"}},
	}
	const sandyHillPhrase = "Family skating, public skating and figure skating"
	sandyHillActs := []string{"Family skating", "Figure skating (6+)", "Public skating"}
	for _, tt := range []struct {
		name       string
		groups     []group
		posted     string // "" for a facility-level block
		phrase     string
		within     bool // without across
		wantSplit  bool
		wantActs   []string
		wantGroups []string
		wantOther  bool
	}{
		{
			name: "sandy hill under skating", groups: sandyHill, posted: skating, phrase: sandyHillPhrase,
			wantSplit: true, wantActs: sandyHillActs, wantGroups: []string{ice, skating}, wantOther: true,
		},
		{
			name: "sandy hill under ice sports", groups: sandyHill, posted: ice, phrase: sandyHillPhrase,
			wantSplit: true, wantActs: sandyHillActs, wantGroups: []string{ice, skating}, wantOther: true,
		},
		{
			name: "sandy hill special hours", groups: sandyHill, phrase: sandyHillPhrase,
			wantSplit: true, wantActs: sandyHillActs, wantGroups: []string{ice, skating},
		},
		{
			name: "sandy hill within a group only", groups: sandyHill, posted: skating, phrase: sandyHillPhrase, within: true,
		},
		{
			name: "sandy hill special hours within a group only", groups: sandyHill, phrase: sandyHillPhrase, within: true,
		},
		{
			// two siblings publish the part: no way to choose
			name: "part in two sibling groups",
			groups: []group{
				{skating, []string{"Public skating"}},
				{ice, []string{"Figure skating (6+)"}},
				{other, []string{"Figure skating (6+)"}},
			},
			posted: skating, phrase: "Public skating and figure skating",
		},
		{
			name: "part in two groups, special hours",
			groups: []group{
				{skating, []string{"Public skating", "Figure skating"}},
				{ice, []string{"Figure skating", "Hockey 35+"}},
			},
			phrase: "Public skating, figure skating and hockey 35+",
		},
		{
			name:   "part in no group",
			groups: sandyHill, posted: skating, phrase: "Family skating and pickleball",
		},
		{
			// the posted group has the part, so its sibling's row of the
			// same name is not the notice's
			name: "posted group's own match stands",
			groups: []group{
				{skating, []string{"Public skating", "Figure skating"}},
				{ice, []string{"Figure skating", "Hockey 35+"}},
			},
			posted: skating, phrase: "Public skating and figure skating",
			wantSplit: true, wantActs: []string{"Figure skating", "Public skating"},
		},
		{
			// no part is the posted group's: a wrong-group posting, left to
			// matchOtherGroups
			name: "every part a sibling's",
			groups: []group{
				{skating, []string{"Public skating", "Family skating"}},
				{ice, []string{"Hockey 35+"}},
			},
			posted: ice, phrase: "Family skating and public skating",
		},
		{
			// ambiguous in the posted group: the siblings are not tried
			name: "part ambiguous in the posted group",
			groups: []group{
				{skating, []string{"Public skating", "Figure skating (6+)", "Figure skating (13+)"}},
				{ice, []string{"Figure skating"}},
			},
			posted: skating, phrase: "Public skating and figure skating",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fc := &facCtx{out: &builder{Stats: map[string]int{}}}
			b := &blockCtx{facCtx: fc}
			owner := map[*actEntry]string{}
			for _, g := range tt.groups {
				m := testMatcher(g.acts...)
				m.label = g.label
				for _, e := range m.acts {
					owner[e] = g.label
				}
				fc.matchers = append(fc.matchers, m)
				if g.label == tt.posted {
					b.grp = m
				}
			}
			wq, whole, _, _ := b.matchActivityWhole(tt.phrase)
			_, acts, groups, _, other, ok := b.matchActivityParts(tt.phrase, wq, whole, !tt.within)
			if ok != tt.wantSplit {
				t.Fatalf("split = %v, want %v (whole matched %v, parts %v)", ok, tt.wantSplit, actNames(whole), actNames(acts))
			}
			if !ok {
				return
			}
			if got := actNames(acts); !slices.Equal(got, tt.wantActs) {
				t.Errorf("acts = %v, want %v", got, tt.wantActs)
			}
			if !slices.Equal(groups, tt.wantGroups) {
				t.Errorf("groups = %v, want %v", groups, tt.wantGroups)
			}
			if other != tt.wantOther {
				t.Errorf("other = %v, want %v", other, tt.wantOther)
			}
			// each activity belongs to one of the groups placement will use
			placed := groups
			if len(placed) == 0 {
				placed = []string{tt.posted}
			}
			for _, e := range acts {
				if !slices.Contains(placed, owner[e]) {
					t.Errorf("%v is in %q, not among %v", e.labels, owner[e], placed)
				}
			}
		})
	}
}

// TestConfirmCopies covers the marker on a list spanning groups: it goes only
// when every sibling group the notice reaches has its own copy.
func TestConfirmCopies(t *testing.T) {
	const skating, ice = "skating", "ice sports"
	acts := []string{"Family skating", "Public skating", "Figure skating (6+)"}
	dec12 := &DateSpan{Dates: []schema.Date{schema.MakeDateFromGo(anchorAt(2026, time.December, 12))}}
	dec19 := &DateSpan{Dates: []schema.Date{schema.MakeDateFromGo(anchorAt(2026, time.December, 19))}}
	copyOf := func(group string, dates *DateSpan, scopeGroups []string, q string) rec {
		return rec{kind: "notice", n: notice{
			Group: group, Source: "schedule_changes", Dates: dates,
			Scope:       scope{Level: "activity", Groups: scopeGroups, Activities: acts, MatchQuality: q},
			Effects:     Effects{Cancelled: true},
			Ambiguities: []string{ambOtherGroup},
		}}
	}
	both := []string{skating, ice}
	for _, tt := range []struct {
		name string
		recs []rec
		want []bool // the marker is still on each rec
	}{
		{
			name: "a copy under each group",
			recs: []rec{copyOf(skating, dec12, both, matchFuzzy), copyOf(ice, dec12, both, matchFuzzy)},
			want: []bool{false, false},
		},
		{
			name: "one copy",
			recs: []rec{copyOf(skating, dec12, both, matchFuzzy)},
			want: []bool{true},
		},
		{
			name: "the other copy is for another date",
			recs: []rec{copyOf(skating, dec12, both, matchFuzzy), copyOf(ice, dec19, both, matchFuzzy)},
			want: []bool{true, true},
		},
		{
			name: "the other copy is unresolved",
			recs: []rec{copyOf(skating, dec12, both, matchFuzzy), copyOf(ice, dec12, both, matchMultiple)},
			want: []bool{true, true},
		},
		{
			// every part is the other group's: a wrong-group posting, which
			// its own group's copy does not make less of one
			name: "wrong-group posting beside its own group's copy",
			recs: []rec{copyOf(ice, dec12, []string{skating}, matchFuzzy), copyOf(skating, dec12, nil, matchFuzzy)},
			want: []bool{true, true},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fc := &facCtx{out: &builder{Stats: map[string]int{}}, recs: slices.Clone(tt.recs)}
			for i := range fc.recs {
				fc.recs[i].n.Ambiguities = slices.Clone(fc.recs[i].n.Ambiguities)
			}
			fc.confirmCopies()
			for i, r := range fc.recs {
				if got := slices.Contains(r.n.Ambiguities, ambOtherGroup); got != tt.want[i] {
					t.Errorf("rec %d: marker = %v, want %v", i, got, tt.want[i])
				}
			}
		})
	}
}

// TestKeywordReason covers an effect keyword followed by the reason the city
// sometimes gives for it, which the end-anchored patterns otherwise miss.
func TestKeywordReason(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want string // "" for no match
	}{
		{"All group fitness drop-ins are cancelled due to annual maintenance", "cancelled"},
		{"All changerooms closed for maintenance", "closed"},
		{"Lane swim are cancelled because of a meet", "cancelled"},
		{"All drop-in skating and ice sports cancelled", "cancelled"},
		{"Public skating", ""},
		{"The pool is closed for the season", "closed"},
		{"All other areas of the facility and drop-in programs will be closed during the event", "closed"},
	} {
		m := trailingKwRe.FindStringSubmatch(tt.in)
		got := ""
		if m != nil {
			got = strings.ToLower(m[1])
		}
		if got != tt.want {
			t.Errorf("trailingKwRe(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestDogSwimRe pins what counts as a dog swim. It is deliberately narrow:
// the outdoor pools that announce the same event as a bare date and time say
// nothing about dogs, and are left as unexplained hours rather than guessed at.
func TestDogSwimRe(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want bool
	}{
		{"end of season dog swim", true},
		{"dogs swim free", true},
		{"dog swim", true},
		{"sunday august 30 5 to 6 pm", false},
		{"lane swim", false},
		{"public swim", false},
		{"doggy paddle", false},
	} {
		if got := dogSwimRe.MatchString(tt.in); got != tt.want {
			t.Errorf("dogSwimRe(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

// TestAllSupplementary covers the child list that makes a head a complete item
// rather than an unrecognized one.
func TestAllSupplementary(t *testing.T) {
	link := []anchor{{Href: "https://ottawa.ca/x"}}
	for _, tt := range []struct {
		name  string
		items []liNode
		want  bool
	}{
		{"see-link child", []liNode{{Head: "See Outdoor Pools for more information.", Links: link}}, true},
		{"details-link child", []liNode{{Head: "Details: Outdoor pools", Links: link}}, true},
		{"no children", nil, false},
		{"child with no link", []liNode{{Head: "See Outdoor Pools"}}, false},
		{"child that says something", []liNode{{Head: "Lane swim, 3 to 4 pm, cancelled", Links: link}}, false},
		{"child with its own list", []liNode{{Head: "See Outdoor Pools", Links: link, Items: []liNode{{Head: "x"}}}}, false},
		{"one supplementary, one not", []liNode{
			{Head: "See Outdoor Pools", Links: link},
			{Head: "Family hockey, 12:15 to 2 pm, moved inside", Links: link},
		}, false},
	} {
		if got := allSupplementary(tt.items); got != tt.want {
			t.Errorf("%s: allSupplementary = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestSubjectNamesUnitOfActivity covers the two shapes in the corpus where the
// city closes some of the courts a single drop-in row runs on. Both used to
// resolve to the whole activity and, being open-ended, closed every squash
// session for as long as the notice stood.
func TestSubjectNamesUnitOfActivity(t *testing.T) {
	act := func(labels ...string) []*actEntry {
		out := make([]*actEntry, len(labels))
		for i, l := range labels {
			out[i] = &actEntry{name: l, labels: []string{l}, toks: tokenSet(l)}
		}
		return out
	}
	for _, tt := range []struct {
		subject string
		acts    []*actEntry
		want    bool
		why     string
	}{
		// Bob MacQuarrie: one court of six, reached by the court/courts typo
		{"squash court 3", act("Squash courts 1, 2, 3, 5, 7 and 9 *Reservations required"), true,
			"one of six courts"},
		// Walter Baker: two of four, reached by the plain subset match, which
		// is why this must not be gated on the typo flag
		{"squash courts 3 and 4", act("Squash Courts 2, 3, 4, and 5"), true,
			"two of four courts"},
		// Nepean gives the closed court its own row, so closing it really does
		// close the drop-in
		{"squash court 3", act("Squash court 3"), false,
			"the row is the unit"},
		{"squash courts 1, 2, and 4", act("Squash - courts 1, 2, and 4"), false,
			"names every unit the row runs on"},
		// no numbers on one side or the other
		{"the weight and cardio room", act("Weight and cardio room"), false,
			"no unit numbers at all"},
		{"the pool", act("Lane swim"), false, "no unit numbers in the subject"},
		// numbers that are not unit counts
		{"hockey 50+", act("Hockey 50+ and 18+"), false, "an age range, not a unit"},
		// a unit the row does not run on says nothing about the row
		{"squash court 6", act("Squash courts 1, 2, 3, 5, 7 and 9"), false,
			"the subject's unit is not one of the row's"},
	} {
		if got := subjectNamesUnitOfActivity(tt.subject, tt.acts); got != tt.want {
			t.Errorf("subjectNamesUnitOfActivity(%q, %q) = %v, want %v (%s)",
				tt.subject, tt.acts[0].name, got, tt.want, tt.why)
		}
	}
	if subjectNamesUnitOfActivity("squash court 3", nil) {
		t.Error("no matched activity must never narrow")
	}
}

// TestGroupsForPart pins the facility-level "X is closed and all programs
// cancelled" routing: the closed part claims the groups whose title names it,
// and a part no title names claims nothing rather than the whole facility.
// Bob MacQuarrie's squash closure struck every session at the complex before.
func TestGroupsForPart(t *testing.T) {
	var ms []*groupMatcher
	for _, l := range []string{
		"Drop-in schedule - swim and aquafitness",
		"Drop-in schedule - weight and cardio room",
		"Drop-in schedule - group fitness",
		"Drop-in schedule - squash and racquetball",
		"Drop-in schedule - skating",
		"Drop-in schedule - gymnasium sports",
	} {
		ms = append(ms, &groupMatcher{label: l, titleToks: tokenSet(l)})
	}
	for _, tt := range []struct {
		part string
		want []string
	}{
		{"squash and racquetball courts", []string{"Drop-in schedule - squash and racquetball"}},
		{"pool", []string{"Drop-in schedule - swim and aquafitness"}},
		{"weight and cardio room", []string{"Drop-in schedule - weight and cardio room"}},
		{"pool and gymnasium", []string{"Drop-in schedule - gymnasium sports", "Drop-in schedule - swim and aquafitness"}},
		{"pool and arena", []string{"Drop-in schedule - swim and aquafitness"}},
		{"arena and sauna", nil},
		{"therapeutic pool", nil},
		{"arena", nil},
		{"room", nil},
	} {
		if got := groupsForPart(ms, tt.part); !slices.Equal(got, tt.want) {
			t.Errorf("groupsForPart(%q) = %q, want %q", tt.part, got, tt.want)
		}
	}
}

func TestAllProgramsClass(t *testing.T) {
	for in, want := range map[string]string{
		"the pool is closed and all programs cancelled":                                     "",
		"squash and racquetball courts are closed and all drop ins cancelled":               "",
		"the weight and cardio room is closed and all group fitness drop ins are cancelled": "group fitness",
		"the pool is closed and all swim and aquafit drop ins are cancelled":                "swim and aquafit",
		"the gym is closed and all drop in programs cancelled":                              "",
		"the pool is closed and programs are cancelled until further notice":                "",
		"the arena is closed and drop ins cancelled":                                        "",
	} {
		m := allProgramsRe.FindStringSubmatch(in)
		if m == nil {
			t.Errorf("%q: no match", in)
			continue
		}
		if want == "" && len(classSegments(m[1])) > 0 {
			t.Errorf("%q: class %q, want none", in, m[1])
		}
		if want != "" && strings.TrimSpace(m[1]) != want {
			t.Errorf("%q: class %q, want %q", in, m[1], want)
		}
	}
	for _, in := range []string{"the pool is closed for maintenance", "the pool is closed and programs will resume monday"} {
		if allProgramsRe.MatchString(in) {
			t.Errorf("%q: matched", in)
		}
	}
}

func TestNamesPartOfFacility(t *testing.T) {
	ms := func(labels ...string) []*groupMatcher {
		var ms []*groupMatcher
		for _, l := range labels {
			ms = append(ms, &groupMatcher{label: l, titleToks: tokenSet(l)})
		}
		return ms
	}
	pool := ms("Drop-in schedule - swim")
	complex := ms("Drop-in schedule - swim and aquafitness", "Drop-in schedule - skating")
	if namesPartOfFacility(pool, "pool") {
		t.Error("the pool of a pool is the facility")
	}
	if !namesPartOfFacility(complex, "pool") {
		t.Error("the pool of a complex is a part")
	}
	if namesPartOfFacility(complex, "arena") {
		t.Error("a subject no title names is not a part")
	}
}
