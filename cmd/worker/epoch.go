package main

// A centroid is an average, and an average cannot have a face subtracted from it.
//
// That is the whole problem with correcting a cluster by hand: rejecting the four
// photographs that are somebody else removes the rows, but the number the worker
// compares against still carries their contribution. The cluster keeps attracting
// the same friends, and the person has to reject them again on every pass.
//
// The server therefore counts the human edits it made to a person's links. When
// the local count differs, the average is stale and the only way to recompute it
// is to measure that person's photographs again. Their versions are dropped from
// the local state, so the next cycle treats them as new work, and the links the
// person kept are what seeds the fresh average.
//
// Rejected links are never seeds — they are exactly the faces the average must
// forget — so this converges instead of oscillating.
func (r *runner) refreshCentroids(people []apiPerson, linksByPerson map[string][]string) int {
	stale := 0
	for _, person := range people {
		if person.DeletedAt != "" || person.MergedInto != "" {
			continue
		}
		if r.state.Epochs[person.ID] == person.CentroidEpoch {
			continue
		}
		// First sighting of this person: adopt the epoch without throwing away a
		// centroid that may have been built by an older, entirely correct run.
		// Treating the unseen zero as a change would discard and re-measure every
		// person on the first cycle after an upgrade — a full re-analysis disguised
		// as a migration.
		if _, known := r.state.Epochs[person.ID]; !known {
			r.state.Epochs[person.ID] = person.CentroidEpoch
			continue
		}
		delete(r.state.Centroids, person.ID)
		r.state.Epochs[person.ID] = person.CentroidEpoch
		// Re-analysing is the only way to get the individual faces back, so every
		// photograph still filed here becomes pending work.
		for _, photoID := range linksByPerson[person.ID] {
			delete(r.state.Versions, photoID)
		}
		stale++
	}
	// A person that no longer exists keeps no epoch either, or the map grows
	// forever on a long-lived machine.
	live := make(map[string]bool, len(people))
	for _, person := range people {
		live[person.ID] = true
	}
	for id := range r.state.Epochs {
		if !live[id] {
			delete(r.state.Epochs, id)
		}
	}
	if stale > 0 && r.log != nil {
		r.log.Info("centroids recomputed after a manual correction", "people", stale)
	}
	return stale
}

// linksByPerson indexes the server's links by the person they are filed under,
// skipping rejected pairs because those are the ones being forgotten.
func linksByPerson(links []apiLink) map[string][]string {
	out := make(map[string][]string, 32)
	for _, link := range links {
		if link.State == "rejected" {
			continue
		}
		out[link.PersonID] = append(out[link.PersonID], link.PhotoID)
	}
	return out
}
