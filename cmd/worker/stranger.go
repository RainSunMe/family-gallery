package main

import (
	"sort"

	"github.com/RainSunMe/family-gallery/internal/analysis"
)

// strangerSimilarity is the similarity below which a single-photograph cluster is
// considered unrelated to everyone the household has named.
//
// It is not a tuned number. Two measurements frame it, taken from this library:
// the same person split into two clusters scores no lower than 0.283, and two
// clearly different people score no higher than 0.343. So no threshold separates
// those two populations — which is exactly why this is a flag a person can
// override rather than a deletion. 0.35 sits just above the highest
// different-person pair, so it flags the clusters that resemble nobody, and the
// borderline band it cannot resolve stays on the roster where it can be seen.
const strangerSimilarity = 0.35

// strangerFlag is one person's bystander verdict, as sent to the server.
type strangerFlag struct {
	PersonID string `json:"person_id"`
	Suspect  bool   `json:"suspect"`
}

// strangers decides which clusters are bystanders.
//
// The evidence is deliberately narrow. A cluster is a bystander only when all of
// these hold:
//
//   - nobody has named it, because a name is a person saying "this is real" and
//     outranks any similarity score;
//   - it has exactly one photograph, because a second appearance is the single
//     strongest sign that someone is not a passer-by;
//   - it resembles no named person, measured against every named centroid;
//   - at least one person has been named at all, otherwise "resembles nobody"
//     is vacuously true for the whole library and would empty the roster.
//
// The verdict is recomputed for every eligible cluster on every cycle and sent
// whole, because it depends on the names: naming one person changes the answer
// for everyone else.
func (r *runner) strangers(people []apiPerson) []strangerFlag {
	named := make([]analysis.Centroid, 0, len(people))
	namedCount := 0
	for _, person := range people {
		if person.DeletedAt != "" || person.MergedInto != "" {
			continue
		}
		if person.Label == "" {
			continue
		}
		namedCount++
		if centroid, ok := r.state.Centroids[person.ID]; ok && len(centroid.Vector) > 0 {
			named = append(named, centroid)
		}
	}
	// Without a name there is nothing to compare against: every cluster would
	// "resemble nobody" and the entire roster would be flagged.
	if namedCount == 0 {
		return nil
	}
	sort.Slice(named, func(i, j int) bool { return named[i].PersonID < named[j].PersonID })

	out := make([]strangerFlag, 0, len(people))
	for _, person := range people {
		if person.DeletedAt != "" || person.MergedInto != "" || person.Label != "" {
			continue
		}
		// A person's own decision is final. Recomputing over it is what made a
		// manual mark reappear a cycle later: the rule looks at similarity, a
		// human looked at the photograph, and the human wins.
		if person.SuspectBy == "user" {
			continue
		}
		centroid, ok := r.state.Centroids[person.ID]
		if !ok || len(centroid.Vector) == 0 {
			continue
		}
		// Only single-photograph clusters are eligible. An unnamed cluster with
		// several photographs is somebody the household sees repeatedly but has
		// not labelled yet, and hiding that would be worse than showing a
		// stranger.
		if person.PhotoCount != 1 {
			if person.Suspect {
				out = append(out, strangerFlag{PersonID: person.ID, Suspect: false})
			}
			continue
		}
		best := 0.0
		for _, other := range named {
			if other.PersonID == person.ID {
				continue
			}
			if similarity := analysis.Dot(centroid.Vector, other.Vector); similarity > best {
				best = similarity
			}
		}
		suspect := best < strangerSimilarity
		// Only report a change, so a quiet cycle stays quiet.
		if suspect != person.Suspect {
			out = append(out, strangerFlag{PersonID: person.ID, Suspect: suspect})
		}
	}
	// One line per cycle only when something moved: without it, "the flag was
	// never computed" and "nothing qualified" look identical from outside,
	// which is exactly how this went unnoticed after the image shipped.
	if len(out) > 0 && r.log != nil {
		r.log.Info("passers-by verdict changed", "named", namedCount, "flagged", len(out))
	}
	return out
}
