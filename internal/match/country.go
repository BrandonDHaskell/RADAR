package match

import (
	"regexp"
	"strings"
)

// The patterns below read free-text locations as job boards write them
// ("Remote - UK", "Tokyo, Japan", "Remote - CA; Remote - TX"). They only
// need to be good enough to recognize a posting that is clearly outside the
// US: a place missing from outsideUSPattern lets a posting through, which
// is the safe direction for Stage 0.
var (
	// includesUSPattern matches names that put at least part of a posting in
	// the US, or in a region that contains it. It is checked first, so
	// "New Mexico" and "Melbourne, Florida" are never read as foreign.
	includesUSPattern = wordPattern(
		`us`, `usa`, `u\.s`, `u\.s\.a`, `united states`,
		`north america`, `americas`, `worldwide`, `global`, `anywhere`,

		`alabama`, `alaska`, `arizona`, `arkansas`, `california`, `colorado`,
		`connecticut`, `delaware`, `district of columbia`, `florida`, `georgia`,
		`hawaii`, `idaho`, `illinois`, `indiana`, `iowa`, `kansas`, `kentucky`,
		`louisiana`, `maine`, `maryland`, `massachusetts`, `michigan`,
		`minnesota`, `mississippi`, `missouri`, `montana`, `nebraska`, `nevada`,
		`new hampshire`, `new jersey`, `new mexico`, `new york`,
		`north carolina`, `north dakota`, `ohio`, `oklahoma`, `oregon`,
		`pennsylvania`, `rhode island`, `south carolina`, `south dakota`,
		`tennessee`, `texas`, `utah`, `vermont`, `virginia`, `washington`,
		`wisconsin`, `wyoming`,

		`atlanta`, `austin`, `bay area`, `boston`, `chicago`, `dallas`,
		`denver`, `houston`, `los angeles`, `miami`, `mountain view`, `nyc`,
		`palo alto`, `philadelphia`, `phoenix`, `raleigh`, `salt lake city`,
		`san diego`, `san francisco`, `seattle`, `sunnyvale`,
	)

	// stateCodePattern is case sensitive: lower-case "in", "or" and "me" are
	// ordinary words. "CA" reads as California, never Canada.
	stateCodePattern = regexp.MustCompile(`\b(?:AL|AK|AZ|AR|CA|CO|CT|DE|DC|D\.C|FL|GA|HI|ID|IL|IN|IA|KS|KY|LA|ME|MD|MA|MI|MN|MS|MO|MT|NE|NV|NH|NJ|NM|NY|NC|ND|OH|OK|OR|PA|RI|SC|SD|TN|TX|UT|VT|VA|WA|WV|WI|WY)\b`)

	// outsideUSPattern leaves out names that usually mean a US place when
	// written alone (Georgia, Birmingham) and two-letter country codes, most
	// of which are also state codes.
	outsideUSPattern = wordPattern(
		`emea`, `apac`, `latam`, `eu`, `europe`, `asia`, `latin america`,

		`canada`, `ontario`, `quebec`, `québec`, `alberta`, `british columbia`,
		`toronto`, `montreal`, `montréal`, `vancouver`, `calgary`, `edmonton`,
		`mexico`, `brazil`, `sao paulo`, `são paulo`, `argentina`, `colombia`,
		`chile`, `peru`, `costa rica`, `uruguay`, `bermuda`,

		`uk`, `united kingdom`, `england`, `scotland`, `london`, `ireland`,
		`dublin`, `germany`, `berlin`, `munich`, `france`, `paris`, `spain`,
		`madrid`, `barcelona`, `portugal`, `lisbon`, `italy`, `milan`,
		`netherlands`, `amsterdam`, `belgium`, `brussels`, `luxembourg`,
		`switzerland`, `zurich`, `zürich`, `austria`, `vienna`, `denmark`,
		`copenhagen`, `sweden`, `stockholm`, `norway`, `finland`, `poland`,
		`warsaw`, `czech republic`, `czechia`, `slovakia`, `slovenia`,
		`hungary`, `romania`, `bucharest`, `bulgaria`, `sofia`, `serbia`,
		`croatia`, `greece`, `ukraine`, `estonia`, `latvia`, `lithuania`,
		`vilnius`, `turkey`,

		`israel`, `tel aviv`, `uae`, `united arab emirates`, `abu dhabi`,
		`dubai`, `ksa`, `saudi arabia`, `qatar`, `egypt`, `nigeria`, `kenya`,
		`south africa`,

		`india`, `ind`, `bangalore`, `bengaluru`, `delhi`, `hyderabad`,
		`mumbai`, `pune`, `pakistan`, `singapore`, `japan`, `tokyo`,
		`south korea`, `seoul`, `china`, `beijing`, `shanghai`, `hong kong`,
		`taiwan`, `thailand`, `vietnam`, `indonesia`, `malaysia`,
		`philippines`, `australia`, `aus`, `sydney`, `melbourne`, `canberra`,
		`new zealand`,
	)

	// locationSeparator splits a location that lists several places. Commas
	// are not separators, since they join a city to its country.
	locationSeparator = regexp.MustCompile(`[;•/|]`)
)

// wordPattern compiles a case-insensitive, whole-word match for any of the
// given regular expressions.
func wordPattern(terms ...string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)\b(?:` + strings.Join(terms, "|") + `)\b`)
}

// outsideUS reports whether every place listed in location is recognizably
// outside the US. Anything unclear ("Remote", "Hybrid", an unknown city)
// reports false.
func outsideUS(location string) bool {
	if includesUSPattern.MatchString(location) || stateCodePattern.MatchString(location) {
		return false
	}

	found := false
	for _, place := range locationSeparator.Split(location, -1) {
		if strings.TrimSpace(place) == "" {
			continue
		}
		if !outsideUSPattern.MatchString(place) {
			return false
		}
		found = true
	}
	return found
}

// remoteUSOnly reports whether the location preferences limit remote work
// to the US: there is a "Remote (US)" style entry, and no other remote entry
// ("Remote", "Remote (Canada)") that widens it.
func remoteUSOnly(locations []string) bool {
	usOnly := false
	for _, pref := range locations {
		if !strings.EqualFold(stripParenthetical(strings.TrimSpace(pref)), "remote") {
			continue
		}
		if !isUSQualifier(pref) {
			return false
		}
		usOnly = true
	}
	return usOnly
}

// isUSQualifier reports whether pref ends in a parenthetical naming the US,
// e.g. "Remote (US)" or "Remote (United States)".
func isUSQualifier(pref string) bool {
	_, qualifier, ok := strings.Cut(pref, "(")
	if !ok {
		return false
	}
	qualifier, _, _ = strings.Cut(qualifier, ")")
	qualifier = strings.ToLower(strings.ReplaceAll(qualifier, ".", ""))
	switch strings.TrimSpace(qualifier) {
	case "us", "usa", "us only", "usa only", "united states", "united states only", "united states of america":
		return true
	}
	return false
}
