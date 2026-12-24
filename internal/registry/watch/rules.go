package watch

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/registry"
)

// Why a problem is drafted (docs/REGISTRY-WATCH.md, "What is drafted"). A
// match that meets none of these isn't: only the app's project can update
// a library inside its image, and the update bot will propose the image
// when it does.
const (
	// RuleOwn: the app's own advisory, critical in Roostack's meaning.
	RuleOwn = "own"
	// RuleExploited: it's being used in attacks, wherever it is.
	RuleExploited = "exploited"
	// RuleSoon: attacks are likely very soon.
	RuleSoon = "soon"
)

const (
	// freshFor is how long after it's published a problem in a part that
	// visitors reach is drafted on what it allows alone. Attacks on such
	// parts start within days (CISA listed PHP's CVE-2026-109618 five days
	// after it was published, when EPSS had said 5% on its first day), but
	// a record can take ten days to reach OSV, and a package can join the
	// registry with an old version. After a month, it takes a sign.
	freshFor = 30 * 24 * time.Hour
	// epssLikely is the EPSS score that is a sign of attacks to come. Most
	// problems score under 1%, and of those found from October to December
	// 2026 that anyone could use to reach data, only six libraries' passed 10%.
	epssLikely = 0.10
)

// ruleFor is the rule a match is drafted by and, for people, why; "" when
// it isn't.
func ruleFor(f Finding, now time.Time) (rule, why string) {
	own := f.Purl == "" && f.Package != ""
	switch {
	case len(f.Affected) == 0:
		return "", ""
	case f.Exploited:
		return RuleExploited, "it's being used in attacks"
	case own:
		if f.Weak == "" && f.Severity == registry.SeverityCritical {
			return RuleOwn, "it's the app's own advisory, and critical"
		}
		return "", ""
	}
	// A sign that attacks are coming, whatever the part.
	sign := ""
	switch {
	case f.EPSS >= epssLikely:
		sign = "EPSS gives it a " + strconv.FormatFloat(f.EPSS*100, 'f', 0, 64) + "% chance of being exploited in the next 30 days"
	case f.PublicExploit || f.CVSS.Exploit:
		sign = "an exploit for it is public"
	}
	fresh := !f.Published.IsZero() && now.Sub(f.Published) <= freshFor
	switch {
	case f.Part != "" && f.CVSS.Serious() && sign != "":
		return RuleSoon, fmt.Sprintf("visitors reach %s before signing in, and %s", f.Part, sign)
	case f.Part != "" && f.CVSS.Serious() && fresh:
		return RuleSoon, fmt.Sprintf("visitors reach %s before signing in, anyone can use the problem, and it was published on %s", f.Part, f.Published.Format("2 January"))
	case f.CVSS.Serious() && fresh && sign != "":
		return RuleSoon, "anyone can use it, it's new, and " + sign
	}
	return "", ""
}

// needsPerson says whether a match that isn't drafted needs someone's
// decision, for the digest: an app's own advisory rated high or unclear
// about versions, one about Roostack's own parts, or a problem being used
// in attacks that's matched by name only. A library's never does.
func needsPerson(f Finding) bool {
	return f.Purl == "" && !strings.HasPrefix(f.Source, "OSV, for ") && (f.Exploited || f.Severity != registry.SeverityLow || f.Unclear)
}
