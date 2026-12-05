package teams

import "testing"

func TestCompatible(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"NE Patriots", "New England Patriots", true},
		{"LA Dodgers", "Los Angeles Dodgers", true},
		{"LA Angels", "Los Angeles Dodgers", false},
		{"SMU", "SMU Mustangs", true},
		{"SMU (#19)", "SMU Mustangs", true},
		{"Florida State", "Florida State Seminoles", true},
		{"Florida", "Florida State Seminoles", false},
		{"NY Mets", "New York Yankees", false},
		{"Athletics", "Athletics", true},
		{"St. Louis Cardinals", "STL Cardinals", true},
		// Real week-2 college spellings from DraftKings / Bovada vs The Odds API
		{"Alabama", "Alabama Crimson Tide", true},
		{"Alabama (#13)", "Alabama Crimson Tide", true},
		{"Duke", "Duke Blue Devils", true},
		{"Rutgers", "Rutgers Scarlet Knights", true},
		{"Illinois", "Illinois Fighting Illini", true},
		{"Army", "Army Black Knights", true},
		{"Texas", "Texas Tech Red Raiders", false},
		{"Texas", "Texas A&M Aggies", false},
		{"Texas", "Texas Longhorns", true},
		{"Ohio", "Ohio State Buckeyes", false},
		{"Ohio", "Ohio Bobcats", true},
		{"Miami", "Miami (OH) RedHawks", false},
		{"Miami", "Miami Hurricanes", true},
		{"Miami (OH)", "Miami (OH) RedHawks", true},
		{"Miami (OH)", "Miami Hurricanes", false},
		{"Central Florida", "UCF Knights", true},
		{"Connecticut", "UConn Huskies", true},
		{"UL Lafayette", "Louisiana Ragin Cajuns", true},
		{"Louisiana", "Louisiana Ragin Cajuns", true},
		{"Louisiana", "Louisiana Tech Bulldogs", false},
		{"ULM", "UL Monroe Warhawks", true},
		{"Southern Miss", "Southern Mississippi Golden Eagles", true},
		{"FIU", "Florida International Panthers", true},
		{"Middle Tennessee State", "Middle Tennessee Blue Raiders", true},
		{"Middle Tennessee", "Middle Tennessee Blue Raiders", true},
		{"Sam Houston", "Sam Houston State Bearkats", true},
		{"Sam Houston State", "Sam Houston State Bearkats", true},
		{"Georgia Bulldogs", "Mississippi State Bulldogs", false},
		{"Georgia", "Georgia Tech Yellow Jackets", false},
		{"Georgia", "Georgia Southern Eagles", false},
		{"Georgia", "Georgia Bulldogs", true},

		// ESPN vs The Odds API (live NCAAF misses, 2026-11)
		{"San José State Spartans", "San Jose State Spartans", true},
		{"Hawai'i Rainbow Warriors", "Hawaii Rainbow Warriors", true},
		{"Louisiana Ragin' Cajuns", "Louisiana Ragin Cajuns", true},
		{"App State Mountaineers", "Appalachian State Mountaineers", true},
		{"Southern Miss Golden Eagles", "Southern Mississippi Golden Eagles", true},
		{"Sam Houston Bearkats", "Sam Houston State Bearkats", true},
		{"Massachusetts Minutemen", "UMass Minutemen", true},
		{"Youngstown State Penguins", "Youngstown St Penguins", true},

		// College basketball: live DraftKings / Bovada spellings vs ESPN
		{"Saint Bonaventure", "St. Bonaventure Bonnies", true},
		{"ETSU", "East Tennessee State Buccaneers", true},
		{"Queens NC", "Queens University Royals", true},
		{"LIU", "Long Island University Sharks", true},
		{"North Carolina A&T", "North Carolina A&T Aggies", true},
		{"MD Eastern Shore", "Maryland Eastern Shore Hawks", true},
		{"Saint Thomas MN", "St. Thomas Tommies", true},
		{"St. Thomas MN", "St. Thomas Tommies", true},
		{"USC Upstate", "South Carolina Upstate Spartans", true},
		{"NC Central", "North Carolina Central Eagles", true},
		{"Southern University", "Southern Jaguars", true},
		{"A&M-Corpus Christi", "Texas A&M-Corpus Christi Islanders", true},
		{"Texas A&M Corpus Christi", "Texas A&M-Corpus Christi Islanders", true},
		{"CSUN", "Cal State Northridge Matadors", true},
		{"CS Northridge", "Cal State Northridge Matadors", true},
		{"CSU Bakersfield", "Cal State Bakersfield Roadrunners", true},
		{"CS Fullerton", "Cal State Fullerton Titans", true},
		{"Detroit U", "Detroit Mercy Titans", true},
		{"Detroit\u00a0U", "Detroit Mercy Titans", true}, // live Bovada NBSP
		{"IPFW", "Purdue Fort Wayne Mastodons", true},
		{"MD Baltimore County", "UMBC Retrievers", true},
		{"Nebraska Omaha", "Omaha Mavericks", true},
		{"Wisconsin Green Bay", "Green Bay Phoenix", true},
		{"Wisconsin Milwaukee", "Milwaukee Panthers", true},
		{"Saint Mary's CA", "Saint Mary's Gaels", true},
		{"Denver U", "Denver Pioneers", true},
		{"Nicholls State", "Nicholls Colonels", true},
		{"McNeese State", "McNeese Cowboys", true},
		{"Boston U", "Boston University Terriers", true},
		{"UMKC", "Kansas City Roos", true},
		{"Seattle", "Seattle U Redhawks", true},
		{"Mt. St. Mary's", "Mount St. Mary's Mountaineers", true},
		{"Michigan St Spartans", "Michigan State Spartans", true},

		// Qualified schools a shorter name must not claim
		{"North Carolina", "North Carolina A&T Aggies", false},
		{"North Carolina", "North Carolina Central Eagles", false},
		{"North Carolina", "North Carolina Tar Heels", true},
		{"Kansas", "Kansas City Roos", false},
		{"Kansas", "Kansas State Wildcats", false},
		{"Houston", "Houston Christian Huskies", false},
		{"Texas A&M", "Texas A&M-Corpus Christi Islanders", false},
		{"Purdue", "Purdue Fort Wayne Mastodons", false},
		{"Detroit Pistons", "Detroit Mercy Titans", false},
		{"UMass", "UMass Lowell River Hawks", false},
		{"Boston College", "Boston University Terriers", false},
		{"Southern", "Southern Miss Golden Eagles", false},
		{"Florida", "Florida Atlantic Owls", false},
		{"Mississippi", "Mississippi Valley State Delta Devils", false},
	}
	for _, c := range cases {
		if got := Compatible(c.a, c.b); got != c.want {
			t.Errorf("Compatible(%q, %q) = %v, want %v (tokens %v / %v)", c.a, c.b, got, c.want, Tokens(c.a), Tokens(c.b))
		}
		// Callers pass either feed first (books: book, game; ESPN: event, game)
		if got := Compatible(c.b, c.a); got != c.want {
			t.Errorf("Compatible(%q, %q) = %v, want %v (argument order must not matter)", c.b, c.a, got, c.want)
		}
	}
}

func TestTokensAliasIsIdempotent(t *testing.T) {
	got := Tokens("Sam Houston State Bearkats")
	want := []string{"sam", "houston", "state", "bearkats"}
	if len(got) != len(want) {
		t.Fatalf("Tokens = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Tokens = %v, want %v", got, want)
		}
	}
}

func TestEqualAndSameNickname(t *testing.T) {
	if !Equal("San José State Spartans", "San Jose State Spartans") {
		t.Error("accent-folded names should be Equal")
	}
	if Equal("Florida State Seminoles", "Florida Gators") {
		t.Error("different schools are not Equal")
	}
	if !SameNickname("CSU Northridge Matadors", "Cal State Northridge Matadors") {
		t.Error("shared nickname not detected")
	}
	if SameNickname("Duke", "Duke Blue Devils") {
		t.Error("a lone school token has no nickname")
	}
}

func TestResolve(t *testing.T) {
	cands := []string{"San José State Spartans", "Hawai'i Rainbow Warriors", "Florida State Seminoles", "Florida Gators", "Youngstown State Penguins"}
	cases := []struct {
		name, want string
		ok         bool
	}{
		{"San Jose State Spartans", "San José State Spartans", true},
		{"Hawaii Rainbow Warriors", "Hawai'i Rainbow Warriors", true},
		{"Youngstown St Penguins", "Youngstown State Penguins", true},
		{"Florida Gators", "Florida Gators", true},
		{"Florida", "Florida Gators", true}, // "Florida" can't claim Florida State
		{"Ohio State Buckeyes", "", false},
	}
	for _, c := range cases {
		got, ok := Resolve(c.name, cands)
		if got != c.want || ok != c.ok {
			t.Errorf("Resolve(%q) = %q, %v; want %q, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}
