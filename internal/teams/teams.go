// Package teams reconciles the many spellings of a team name across
// sources — The Odds API, ESPN, DraftKings, Bovada — so games can be
// matched without a hand-kept id table. Everything is token-based:
// names normalize to lowercase tokens (accents folded, punctuation
// dropped, school aliases rewritten), then two spellings are compatible
// when one is a qualified prefix of the other or they share a nickname
// behind an abbreviated city.
package teams

import (
	"regexp"
	"sort"
	"strings"
)

var (
	parenRe = regexp.MustCompile(`\(([^)]*)\)`)
	punctRe = regexp.MustCompile(`[^a-z0-9 ]`)
	rankRe  = regexp.MustCompile(`\(#\d+\)`)
)

// accents folds the diacritics that show up in team names ("San José
// State", "Hawai'i" is handled by punctuation stripping).
var accents = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ä", "a", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i", "ó", "o", "ò", "o", "ô", "o", "ö", "o",
	"ú", "u", "ù", "u", "û", "u", "ü", "u", "ñ", "n", "ç", "c")

// aliases rewrite a source's school spelling to one canonical form,
// matched as a whole-token prefix of the normalized name (after the
// saint/state rewrite below, so "st" in a key means "state" unless it is
// the first token). Both sides of every comparison are rewritten, so the
// target only has to be consistent, not any particular source's spelling.
var aliases = map[string]string{
	"central florida":        "ucf",
	"connecticut":            "uconn",
	"ul lafayette":           "louisiana",
	"louisiana lafayette":    "louisiana",
	"ulm":                    "ul monroe",
	"louisiana monroe":       "ul monroe",
	"southern miss":          "southern mississippi",
	"fiu":                    "florida international",
	"middle tennessee state": "middle tennessee",
	"sam houston":            "sam houston state",
	"app state":              "appalachian state",
	"pitt":                   "pittsburgh",
	"usf":                    "south florida",
	"miami fl":               "miami",
	"miami florida":          "miami",
	"miami ohio":             "miami oh",
	"massachusetts":          "umass",

	// College basketball: the ~360-team D1 field brings the book
	// abbreviations seen on live DraftKings/Bovada slates (2026-12).
	"etsu":                      "east tennessee state",
	"liu":                       "long island university",
	"long island":               "long island university",
	"queens nc":                 "queens university",
	"queens":                    "queens university",
	"st thomas mn":              "st thomas",
	"st marys ca":               "st marys",
	"usc upstate":               "south carolina upstate",
	"nc central":                "north carolina central",
	"nc state":                  "north carolina state",
	"nc at":                     "north carolina at",
	"md eastern shore":          "maryland eastern shore",
	"md baltimore county":       "umbc",
	"maryland baltimore county": "umbc",
	"southern university":       "southern jaguars",
	"am corpus christi":         "texas am corpus christi",
	"texas am cc":               "texas am corpus christi",
	"nicholls state":            "nicholls",
	"mcneese state":             "mcneese",
	"cs northridge":             "cal state northridge",
	"csun":                      "cal state northridge",
	"csu northridge":            "cal state northridge",
	"cs bakersfield":            "cal state bakersfield",
	"csu bakersfield":           "cal state bakersfield",
	"cs fullerton":              "cal state fullerton",
	"csu fullerton":             "cal state fullerton",
	"detroit u":                 "detroit mercy",
	"ipfw":                      "purdue fort wayne",
	"fort wayne":                "purdue fort wayne",
	"nebraska omaha":            "omaha",
	"wisconsin green bay":       "green bay",
	"wisconsin milwaukee":       "milwaukee",
	"umkc":                      "kansas city",
	"denver u":                  "denver",
	"boston u":                  "boston university",
	"seattle u":                 "seattle",
	"uic":                       "illinois chicago",
	"siue":                      "siu edwardsville",
	"vcu":                       "virginia commonwealth",
	"utep":                      "ut el paso",
	"utsa":                      "ut san antonio",
	"ut arlington":              "texas arlington",
	"ut martin":                 "tennessee martin",
	"ut rio grande valley":      "utrgv",
	"texas rio grande valley":   "utrgv",
	"fgcu":                      "florida gulf coast",
	"famu":                      "florida am",
	"loyola chi":                "loyola chicago",
	"loyola md":                 "loyola maryland",
	"lmu":                       "loyola marymount",
	"se missouri state":         "southeast missouri state",
	"se louisiana":              "southeastern louisiana",
	"miss valley state":         "mississippi valley state",
	"mississippi valley":        "mississippi valley state",
	"ark pine bluff":            "arkansas pine bluff",
	"prairie view":              "prairie view am",
	"grambling":                 "grambling state",
	"tarleton":                  "tarleton state",
	"albany":                    "ualbany",
	"st francis pa":             "st francis",
	"citadel":                   "the citadel",
	"william mary":              "william and mary",
	"charleston cofc":           "charleston",
	"college of charleston":     "charleston",
	"central connecticut state": "central connecticut",
	"cal baptist":               "california baptist",
	"houston baptist":           "houston christian",
	"iupui":                     "iu indianapolis",
	"texas am corpus":           "texas am corpus christi",
	"southeast missouri":        "southeast missouri state",
	"texas am commerce":         "east texas am",
	"st josephs pa":             "st josephs",
}

// aliasKeys holds the alias keys longest first, so a specific rewrite
// ("texas am corpus christi") always beats a shorter one that is also a
// prefix, and map iteration order can never change the result.
var aliasKeys = func() []string {
	keys := make([]string, 0, len(aliases))
	for k := range aliases {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return keys
}()

// qualifiers are tokens that, right after a shorter name ends, make the
// longer name a different school: "Florida" is not "Florida State",
// "Miami" is not "Miami (OH)", "North Carolina" is not "North Carolina
// A&T", "Kansas" is not "Kansas City".
var qualifiers = map[string]bool{
	"state": true, "tech": true, "am": true, "oh": true, "southern": true,
	"central": true, "city": true, "christian": true, "baptist": true,
	"atlantic": true, "gulf": true, "international": true, "valley": true,
	"upstate": true, "eastern": true, "western": true, "northern": true,
	"martin": true, "pine": true, "mercy": true, "fort": true, "chicago": true,
	"lowell": true, "corpus": true, "commerce": true, "poly": true, "at": true,
	"university": true, "college": true, "maryland": true, "marymount": true,
	"wesleyan": true, "edwardsville": true, "el": true, "san": true,
	"mississippi": true, "utah": true, "indiana": true, "illinois": true,
}

// Tokens normalizes a team name: lowercase, ranks dropped, accents
// folded, hyphens split, punctuation removed, a leading "saint"/"st"
// read as saint and any later "st" as state, then school aliases applied.
func Tokens(name string) []string {
	s := strings.ToLower(rankRe.ReplaceAllString(name, " "))
	s = accents.Replace(s)
	s = strings.ReplaceAll(s, "\u00a0", " ") // Bovada pads some names with NBSP
	s = strings.ReplaceAll(s, "-", " ")
	s = strings.ReplaceAll(s, "/", " ")
	s = parenRe.ReplaceAllString(s, " $1 ") // keep "(OH)" as a token
	s = punctRe.ReplaceAllString(s, "")
	toks := strings.Fields(s)
	for i, t := range toks {
		switch {
		case i == 0 && (t == "saint" || t == "st"):
			toks[i] = "st"
		case i == 0 && t == "mt":
			toks[i] = "mount"
		case i > 0 && (t == "st" || t == "saint") && toks[i-1] == "mount":
			toks[i] = "st" // "Mount St. Mary's" is a saint
		case i > 0 && t == "st":
			toks[i] = "state"
		}
	}
	s = strings.Join(toks, " ")
	for _, from := range aliasKeys {
		to := aliases[from]
		if s == from || strings.HasPrefix(s, from+" ") {
			rest := s[len(from):]
			// Idempotent: "Sam Houston State" must not become "sam
			// houston state state" via the "sam houston" alias.
			if strings.HasPrefix(to, from+" ") && (s == to || strings.HasPrefix(s, to+" ")) {
				break
			}
			s = to + rest
			break
		}
	}
	return strings.Fields(s)
}

// Compatible decides whether two spellings name the same team: either
// one is a prefix of the other ("Florida State" / "Florida State
// Seminoles", "Alabama" / "Alabama Crimson Tide" — but a shorter name
// can't claim a qualified school, so "Florida" never matches Florida
// State), or they share a nickname and the shorter city reads as an
// abbreviation of the longer ("NE Patriots" / "New England Patriots",
// "STL Cardinals" / "St. Louis Cardinals" — not "Georgia Bulldogs" /
// "Mississippi State Bulldogs").
func Compatible(a, b string) bool {
	ta, tb := Tokens(a), Tokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	short, long := ta, tb
	if len(short) > len(long) {
		short, long = long, short
	}
	if isPrefix(short, long) {
		if len(long) > len(short) && qualifiers[long[len(short)]] {
			return false
		}
		return true
	}
	if short[len(short)-1] != long[len(long)-1] {
		return false
	}
	cityShort := strings.Join(short[:len(short)-1], "")
	cityLong := strings.Join(long[:len(long)-1], "")
	if cityShort == "" || cityLong == "" {
		return true
	}
	// Equal token counts leave "short" arbitrary: abbreviate either way
	return isSubsequence(cityShort, cityLong) || isSubsequence(cityLong, cityShort)
}

// Equal reports whether two spellings normalize to the same tokens —
// the strict test, for full names from two different feeds ("San Jose
// State Spartans" / "San José State Spartans", "Youngstown St Penguins"
// / "Youngstown State Penguins").
func Equal(a, b string) bool {
	return strings.Join(Tokens(a), " ") == strings.Join(Tokens(b), " ")
}

// SameNickname reports whether two full names end in the same nickname
// token — a weak signal, only meaningful alongside a strong match on the
// opponent (a team plays once a day).
func SameNickname(a, b string) bool {
	ta, tb := Tokens(a), Tokens(b)
	if len(ta) < 2 || len(tb) < 2 {
		return false
	}
	return ta[len(ta)-1] == tb[len(tb)-1]
}

// Leftover is the token-count difference between two spellings: on a tie
// between candidates the more specific match (fewer leftovers) wins.
func Leftover(a, b string) int {
	d := len(Tokens(a)) - len(Tokens(b))
	if d < 0 {
		d = -d
	}
	return d
}

// Resolve finds the one candidate naming the same team as name: an Equal
// match first, then a unique Compatible one. ok is false when nothing or
// more than one candidate fits.
func Resolve(name string, candidates []string) (string, bool) {
	var found string
	n := 0
	for _, c := range candidates {
		if Equal(name, c) {
			found = c
			n++
		}
	}
	if n == 1 {
		return found, true
	}
	if n > 1 {
		return "", false
	}
	for _, c := range candidates {
		if Compatible(name, c) {
			found = c
			n++
		}
	}
	return found, n == 1
}

func isPrefix(short, long []string) bool {
	if len(short) > len(long) {
		return false
	}
	for i := range short {
		if short[i] != long[i] {
			return false
		}
	}
	return true
}

func isSubsequence(sub, s string) bool {
	i := 0
	for j := 0; j < len(s) && i < len(sub); j++ {
		if s[j] == sub[i] {
			i++
		}
	}
	return i == len(sub)
}
